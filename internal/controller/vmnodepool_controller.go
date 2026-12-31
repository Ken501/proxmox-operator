package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// configRefIndex indexes VMNodePools by the CloudInitConfig they use.
const configRefIndex = "spec.cloudInitConfigRef.name"

const (
	// createTimeout is how long a clone may take before the VM counts as failed.
	createTimeout = 30 * time.Minute
	// cloneGrace is how long a VMID recorded for a clone may stay free before the
	// clone counts as never started.
	cloneGrace = 30 * time.Second
	// DefaultMaxNewVMs is the default of MaxNewVMs.
	DefaultMaxNewVMs = 3
	// busyRequeue is how soon a node pool with VMs in flight is checked again.
	busyRequeue = 5 * time.Second
	// shortTask bounds waits for a cloud-init ISO's upload or deletion.
	shortTask = 2 * time.Minute
	// taskWait is how long a pass waits for the tasks of its VMs, all together, before it
	// moves on and lets a later pass follow them. Other node pools wait meanwhile.
	taskWait = 10 * time.Second
	// DefaultVMReadyTimeout is the default of VMReadyTimeout.
	DefaultVMReadyTimeout = 30 * time.Minute
	// destroyPatience is how long Proxmox may refuse to destroy a VM before that is an error.
	// It refuses for a while when Ceph is still removing another disk, for example.
	destroyPatience = 10 * time.Minute
	// shutdownTimeout is how long a VM being deleted may take to shut down before it's
	// powered off.
	shutdownTimeout = time.Minute
	// addressPatience is how long the first boot may take before a VM's message names a
	// missing address as a possible cause.
	addressPatience = 5 * time.Minute
	// failedRequeue is how often a node pool with failed VMs is checked again.
	failedRequeue = 30 * time.Second
	// setUpPatience is how long setting up a new VM may fail before the VM makes way for another.
	setUpPatience = 10 * time.Minute
	// minBackoff and maxBackoff bound the wait after a VM couldn't be created.
	minBackoff = 30 * time.Second
	maxBackoff = 10 * time.Minute
)

// minMemory is the smallest memory Proxmox gives a VM.
var minMemory = resource.MustParse("16Mi")

// VMNodePoolReconciler keeps the VMs of each VMNodePool in line with its spec.
type VMNodePoolReconciler struct {
	client.Client
	// Reader reads Kubernetes nodes, their pods and the key of the hashes past the cache.
	Reader   client.Reader
	Proxmox  ProxmoxAPI
	Recorder events.EventRecorder
	// ResyncPeriod is how often a node pool is checked again when nothing changed in
	// Kubernetes, since Proxmox changes aren't watched.
	ResyncPeriod time.Duration
	// Pool is the Proxmox resource pool the operator's VMs go in.
	Pool string
	// VMIDs limits the VMIDs of new VMs; nil uses Proxmox's next free VMID.
	VMIDs *VMIDRange
	// ClusterID identifies this Kubernetes cluster in the VMs' descriptions.
	ClusterID string
	// VMReadyTimeout is how long after its last start a VM may take to report an address
	// through its QEMU guest agent before it counts as failed. Zero means
	// DefaultVMReadyTimeout.
	VMReadyTimeout time.Duration
	// MaxNewVMs is how many VMs of a node pool are created and booted at the same time,
	// since both load the storage. Zero means DefaultMaxNewVMs.
	MaxNewVMs int
	// DrainTimeout is how long the pods of a VM's Kubernetes node may take to leave before
	// the VM is powered off. Zero neither drains nor deletes nodes.
	DrainTimeout time.Duration
	// LabelNodes keeps the labels and annotations of the VMs' Kubernetes nodes up to date.
	LabelNodes bool
	// CheckAddresses powers off new VMs that get an address the cluster already uses.
	CheckAddresses bool
	// ScaleForPods lets node pools with spec.scaling.pendingPods add VMs for pods that can't
	// be scheduled. For that the operator reads the pods of all namespaces.
	ScaleForPods bool
	// Namespace is the operator's, with the key of the configuration hashes.
	Namespace string
	// Version is the operator's version, which new VMs record.
	Version string
	// ServerVersion returns the API server's version, for example v1.36.0.
	ServerVersion func() (string, error)
	// Now returns the current time; tests replace it.
	Now func() time.Time

	mu       sync.Mutex
	tasks    map[int]vmTask     // VMID → its last task, until it is known to be done
	isos     map[int]string     // VMID → cloud-init ISO volume, read before deletion
	found    map[string]bool    // VMs found in Proxmox whose nodes may still be cordoned
	leftISOs map[string]leftISO // Proxmox node and volume → an ISO that is still to be deleted
	destroys map[int]destroy    // VMID → its destruction, until the VM is gone
	labelled map[int]labelled   // VMID → the last check of its node's labels and annotations
	backoffs map[string]backoff // node pool → when creating VMs may be retried
	// node pool → Proxmox node → when creating a VM there last failed
	failedNodes map[string]map[string]time.Time
	told        map[types.UID]told // pending pod → the last event about it
	tried       map[types.UID]try  // pending pod → the VMs added for it
	failedVMIDs map[int]time.Time  // VMID → when creating a VM with it last failed
	unseen      map[int]unseenDisks
	unfinished  map[int]unfinished    // VMID → since when setting the VM up has failed
	firewalls   map[int]firewallCheck // VMID → the last look at its firewall
	emptyChecks map[string]emptyCheck // node pool → the last look for empty nodes
	moves       map[string]try        // VM → how often its node was being emptied
}

// vmTask is a Proxmox task that works on a VM.
type vmTask struct {
	upid string
	// step says what the task does, for messages: "growing the boot disk".
	step string
}

// unfinished is a new VM that can't be set up.
type unfinished struct {
	vm    string // Proxmox gives VMIDs again
	since time.Time
}

// destroy is the destruction of a VM.
type destroy struct {
	upid     string              // the last task
	disks    map[string][]string // the VM's disks by storage, until that task is done
	refusals time.Time           // when Proxmox first refused it; zero when it didn't
}

type backoff struct {
	until time.Time
	delay time.Duration
}

// diskWait is how long to wait for a VM's node to see the disks of a new clone. NFS
// clients may take a minute by default.
const diskWait = 2 * time.Minute

// unseenDisks is a new VM whose node didn't see all its disks, and since when.
type unseenDisks struct {
	vm    string
	since time.Time
}

// nodeAvoidance is how long other Proxmox nodes and VMIDs are preferred after creating a VM
// failed on or with one.
const nodeAvoidance = 30 * time.Minute

// Reconcile brings one VMNodePool's VMs in line with its spec.
func (r *VMNodePoolReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	res, err := r.reconcile(ctx, req)
	if apierrors.IsConflict(err) {
		// The cache is behind: start over with the current object.
		return ctrl.Result{RequeueAfter: conflictRequeue}, nil
	}
	if err != nil {
		return ctrl.Result{}, err // retried with backoff
	}
	return res, nil
}

func (r *VMNodePoolReconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.mu.Lock()
	if r.tasks == nil {
		r.tasks, r.isos, r.labelled, r.backoffs = map[int]vmTask{}, map[int]string{}, map[int]labelled{}, map[string]backoff{}
		r.failedNodes = map[string]map[string]time.Time{}
		r.failedVMIDs = map[int]time.Time{}
		r.unfinished = map[int]unfinished{}
		r.leftISOs = map[string]leftISO{}
		r.found = map[string]bool{}
		r.unseen = map[int]unseenDisks{}
		r.firewalls = map[int]firewallCheck{}
		r.destroys = map[int]destroy{}
	}
	r.mu.Unlock()

	var nodePool v1alpha1.VMNodePool
	if err := r.Get(ctx, req.NamespacedName, &nodePool); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deleting := !nodePool.DeletionTimestamp.IsZero()
	paused := isPaused(&nodePool)
	if !deleting && !paused && controllerutil.AddFinalizer(&nodePool, v1alpha1.Finalizer) {
		if err := r.Update(ctx, &nodePool); err != nil {
			return ctrl.Result{}, err
		}
	}
	if !deleting && !paused {
		if err := r.forgetReplaced(ctx, &nodePool); err != nil {
			return ctrl.Result{}, err
		}
	}
	base := nodePool.DeepCopy()

	p := &pass{VMNodePoolReconciler: r, nodePool: &nodePool, deleting: deleting, vms: map[int]*observedVM{}, offline: map[int]string{}, newVMs: map[string]v1alpha1.TemplateRef{}, patterns: map[string]string{}}
	if paused {
		return p.watch(ctx, base)
	}
	configCond, problem, cic, err := r.check(ctx, &nodePool)
	if err != nil {
		p.setConditions(configCond, *problem)
		return ctrl.Result{}, errors.Join(err, r.patchStatus(ctx, &nodePool, base))
	}
	p.cic = cic
	if problem != nil {
		p.problem = problem
	}

	if err := p.observe(ctx); err != nil {
		p.setConditions(configCond, unknown(v1alpha1.ReasonProxmoxError, "%v", err))
		return ctrl.Result{}, errors.Join(err, r.patchStatus(ctx, &nodePool, base))
	}
	p.sync(ctx)
	if err := p.recoverSizes(ctx); err != nil { // before anything counts or configures the VMs
		p.setConditions(configCond, unknown(v1alpha1.ReasonReadError, "%v", err))
		return ctrl.Result{}, errors.Join(err, r.patchStatus(ctx, &nodePool, base))
	}
	p.deleteLeftISOs(ctx)
	p.reopenFound(ctx)
	p.failover(ctx)     // before anything counts the VMs
	p.markOutdated(ctx) // before anything is decided by it
	p.demand(ctx)
	p.repair(ctx)
	p.replaceOutdated(ctx)
	p.scale(ctx)
	p.afterScaling(ctx)
	if deletes(nodePool.Status.VMs, base.Status.VMs) {
		// Stored before anything is deleted: another replica that takes over in the middle
		// then knows that these VMs are meant to go.
		if err := r.patchStatus(ctx, &nodePool, base); err != nil {
			return ctrl.Result{}, err
		}
		p.rememberTry()
		base = nodePool.DeepCopy()
	}
	p.progress(ctx)
	p.labelNodes(ctx)
	p.maintenance()
	p.setConditions(configCond, p.readyCondition())

	if err := r.patchStatus(ctx, &nodePool, base); err != nil {
		// Nothing was cloned: the VMIDs weren't recorded.
		return ctrl.Result{}, err
	}
	p.rememberTry()
	if len(p.newVMs) > 0 {
		base = nodePool.DeepCopy()
		if p.cloneNew(ctx) {
			p.setConditions(configCond, p.readyCondition())
			if err := r.patchStatus(ctx, &nodePool, base); err != nil {
				return ctrl.Result{}, err
			}
		}
	}

	if deleting && len(nodePool.Status.VMs) == 0 && len(p.vms) == 0 && !p.waitsForISOs(ctx) {
		p.forgetFailures() // a new node pool with this name starts afresh
		controllerutil.RemoveFinalizer(&nodePool, v1alpha1.Finalizer)
		return ctrl.Result{}, client.IgnoreNotFound(r.Update(ctx, &nodePool))
	}
	return p.result(), errors.Join(p.errs...)
}

// deletes reports whether vms has a VM to delete that old doesn't have as such.
func deletes(vms, old []v1alpha1.VMStatus) bool {
	return slices.ContainsFunc(vms, func(e v1alpha1.VMStatus) bool {
		return e.Phase == v1alpha1.VMPhaseDeleting && !slices.ContainsFunc(old, func(o v1alpha1.VMStatus) bool {
			return o.Name == e.Name && o.Phase == e.Phase
		})
	})
}

// patchStatus writes the node pool's status, failing on a conflicting change so that a
// VMID is only cloned once its reservation is stored.
func (r *VMNodePoolReconciler) patchStatus(ctx context.Context, nodePool, base *v1alpha1.VMNodePool) error {
	nodePool.Status.ObservedGeneration = nodePool.Generation
	if err := r.Status().Patch(ctx, nodePool, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); err != nil {
		if !nodePool.DeletionTimestamp.IsZero() {
			// Already gone: the cache was behind.
			return client.IgnoreNotFound(err)
		}
		return err
	}
	logConditions(ctx, base.Status.Conditions, nodePool.Status.Conditions)
	logVMs(ctx, base.Status.VMs, nodePool.Status.VMs)
	r.eventsForFailures(nodePool, base)
	return nil
}

// eventsForFailures records events for problems that only show in the status: a VM that
// failed, and Proxmox or one of its nodes that can't be reached. Someone works on a paused
// node pool, so its problems are no news.
func (r *VMNodePoolReconciler) eventsForFailures(nodePool, base *v1alpha1.VMNodePool) {
	if isPaused(nodePool) {
		return
	}
	failed := map[string]bool{}
	for _, e := range base.Status.VMs {
		failed[e.Name] = e.Phase == v1alpha1.VMPhaseFailed
	}
	for _, e := range nodePool.Status.VMs {
		if e.Phase == v1alpha1.VMPhaseFailed && !failed[e.Name] {
			record(r.Recorder, nodePool, warning, "VMFailed", fmt.Sprintf("VM %s (VMID %d) failed: %s", e.Name, e.VMID, e.Message))
		}
	}
	c := meta.FindStatusCondition(nodePool.Status.Conditions, v1alpha1.ConditionReady)
	old := meta.FindStatusCondition(base.Status.Conditions, v1alpha1.ConditionReady)
	if c != nil && (c.Reason == v1alpha1.ReasonProxmoxError || c.Reason == v1alpha1.ReasonProxmoxNodeOffline) && (old == nil || old.Reason != c.Reason) {
		record(r.Recorder, nodePool, warning, c.Reason, c.Message)
	}
}

// check returns the node pool's CloudInitConfigReady condition and, when VMs can't be
// created, the Ready condition that says why. cic is set when its config is Ready.
// The error is set only when the request should be retried.
func (r *VMNodePoolReconciler) check(ctx context.Context, nodePool *v1alpha1.VMNodePool) (metav1.Condition, *metav1.Condition, *v1alpha1.CloudInitConfig, error) {
	configCond := metav1.Condition{Type: v1alpha1.ConditionCloudInitConfigReady}
	setConfig := func(c metav1.Condition) {
		configCond.Status, configCond.Reason, configCond.Message = c.Status, c.Reason, c.Message
	}

	var cic v1alpha1.CloudInitConfig
	name := nodePool.Spec.CloudInitConfigRef.Name
	if err := r.Get(ctx, types.NamespacedName{Name: name}, &cic); err != nil {
		if client.IgnoreNotFound(err) != nil {
			c := unknown(v1alpha1.ReasonCloudInitConfigNotFound, "reading CloudInitConfig %q: %v", name, err)
			setConfig(c)
			return configCond, &c, nil, err
		}
		c := notReady(v1alpha1.ReasonCloudInitConfigNotFound, "CloudInitConfig %q doesn't exist", name)
		setConfig(c)
		return configCond, &c, nil, nil
	}
	if c := meta.FindStatusCondition(cic.Status.Conditions, v1alpha1.ConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		msg := "it hasn't been checked yet"
		if c != nil {
			msg = c.Message
		}
		nr := notReady(v1alpha1.ReasonCloudInitConfigNotReady, "CloudInitConfig %q isn't ready: %s", name, msg)
		setConfig(nr)
		return configCond, &nr, nil, nil
	}
	setConfig(metav1.Condition{Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonReady, Message: fmt.Sprintf("CloudInitConfig %q is ready", name)})

	msg := validateVMSpec(nodePool.Spec.VM)
	if sc := nodePool.Spec.Scaling; sc != nil {
		for i, size := range sc.Sizes {
			msg = cmp.Or(msg, validateMemory(fmt.Sprintf("scaling.sizes[%d].memory", i), size.Memory))
		}
	}
	if msg == "" {
		msg = validateBudgets(nodePool.Spec.Disruption.Budgets)
	}
	if q := nodePool.Spec.Placement.MinFreeMemory; msg == "" && q != nil && q.Sign() < 0 {
		msg = fmt.Sprintf("placement.minFreeMemory %s is negative", q.String())
	}
	if msg != "" {
		c := notReady(v1alpha1.ReasonInvalidSpec, "%s", msg)
		return configCond, &c, &cic, nil
	}

	where := nodePool.Spec.Placement
	if named := slices.Concat(where.Nodes, slices.Sorted(maps.Keys(where.Weights))); len(named) > 0 {
		nodes, err := r.Proxmox.Resources(ctx, proxmox.ResourceNode)
		if err != nil {
			c := unknown(v1alpha1.ReasonProxmoxError, "listing nodes: %v", err)
			return configCond, &c, &cic, err
		}
		var missing []string
		for _, want := range named {
			if !slices.Contains(missing, want) && !slices.ContainsFunc(nodes, func(n proxmox.Resource) bool { return n.Node == want }) {
				missing = append(missing, want)
			}
		}
		if len(missing) > 0 {
			c := notReady(v1alpha1.ReasonNodeNotFound, "placement nodes %s don't exist or aren't visible to the operator's API token", strings.Join(missing, ", "))
			return configCond, &c, &cic, nil
		}
	}
	return configCond, nil, &cic, nil
}

func validateMemory(field string, memory resource.Quantity) string {
	if memory.Cmp(minMemory) < 0 {
		return fmt.Sprintf("%s %s is less than the 16Mi Proxmox requires", field, memory.String())
	}
	if memory.Value()%(1<<20) != 0 {
		return fmt.Sprintf("%s %s is not a whole number of MiB", field, memory.String())
	}
	return ""
}

// validateVMSpec returns what is wrong with vm, or "" when it's valid.
func validateVMSpec(vm v1alpha1.VMSpec) string {
	if msg := validateMemory("vm.memory", vm.Memory); msg != "" {
		return msg
	}
	if vm.DiskSize != nil && vm.DiskSize.Value()%(1<<20) != 0 {
		return fmt.Sprintf("vm.diskSize %s is not a whole number of MiB", vm.DiskSize.String())
	}
	for i, d := range vm.ExtraDisks {
		if d.Size.Value() <= 0 || d.Size.Value()%(1<<30) != 0 {
			return fmt.Sprintf("vm.extraDisks[%d].size %s is not a whole number of GiB", i, d.Size.String())
		}
	}
	return ""
}

func (r *VMNodePoolReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// event records an event of a VM on the node pool, and logs it.
func (p *pass) event(ctx context.Context, e *v1alpha1.VMStatus, eventType, reason, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	vmLog(ctx, e).Info(text, "reason", reason)
	record(p.Recorder, p.nodePool, eventType, reason, text)
}

// nodePoolsForConfig maps a CloudInitConfig to the VMNodePools that use it.
func (r *VMNodePoolReconciler) nodePoolsForConfig(ctx context.Context, obj client.Object) []reconcile.Request {
	var nodePools v1alpha1.VMNodePoolList
	if err := r.List(ctx, &nodePools, client.MatchingFields{configRefIndex: obj.GetName()}); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "listing the VMNodePools of a CloudInitConfig", "cloudInitConfig", obj.GetName())
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(nodePools.Items))
	for _, c := range nodePools.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: c.Name}})
	}
	return reqs
}

// nodePoolOfHostConfig returns the node pool whose VMs a HostConfig configures.
func nodePoolOfHostConfig(_ context.Context, obj client.Object) []reconcile.Request {
	ref := obj.(*v1alpha1.HostConfig).Spec.VMNodePoolRef
	if ref == nil {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: ref.Name}}}
}

// poolCares lets the events of a HostConfig through that matter to its node pool: whether it joins
// the VMs to Kubernetes, without which no VM is added for pending pods, the versions they get,
// and a host's Kubernetes node that is Ready for the first time, or again.
var poolCares = predicate.Funcs{
	CreateFunc:  func(e event.CreateEvent) bool { return joins(e.Object.(*v1alpha1.HostConfig)) },
	DeleteFunc:  func(e event.DeleteEvent) bool { return joins(e.Object.(*v1alpha1.HostConfig)) },
	GenericFunc: func(event.GenericEvent) bool { return false },
	UpdateFunc: func(e event.UpdateEvent) bool {
		was, is := e.ObjectOld.(*v1alpha1.HostConfig), e.ObjectNew.(*v1alpha1.HostConfig)
		if joins(was) != joins(is) || joins(is) && (was.Spec.VMNodePoolRef.Name != is.Spec.VMNodePoolRef.Name ||
			!equality.Semantic.DeepEqual(versionsOf(was), versionsOf(is)) || latestOf(was) != latestOf(is)) {
			return true
		}
		before := map[string]bool{}
		for _, h := range was.Status.Hosts {
			before[h.Name] = ptrValue(h.NodeReady)
		}
		return slices.ContainsFunc(is.Status.Hosts, func(h v1alpha1.HostStatus) bool {
			return ptrValue(h.NodeReady) && !before[h.Name]
		})
	},
}

// SetupWithManager registers the reconciler.
func (r *VMNodePoolReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.VMNodePool{}, configRefIndex, func(obj client.Object) []string {
		return []string{obj.(*v1alpha1.VMNodePool).Spec.CloudInitConfigRef.Name}
	}); err != nil {
		return err
	}
	b := ctrl.NewControllerManagedBy(mgr).
		// Status updates don't change the generation, so they don't trigger a pass.
		// A node pool being deleted always does, so its VMs are deleted promptly.
		For(&v1alpha1.VMNodePool{}, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{}, // PausedAnnotation
			predicate.NewPredicateFuncs(func(o client.Object) bool { return !o.GetDeletionTimestamp().IsZero() }),
		))).
		// A config's status matters too: node pools wait for it to be Ready.
		Watches(&v1alpha1.CloudInitConfig{}, handler.EnqueueRequestsFromMapFunc(r.nodePoolsForConfig)).
		// Without a HostConfig that joins the VMs, no VM is added for pending pods; and a node that
		// has just joined gets its role and annotations.
		Watches(&v1alpha1.HostConfig{}, handler.EnqueueRequestsFromMapFunc(nodePoolOfHostConfig), builder.WithPredicates(poolCares)).
		Named("vmnodepool")
	if r.ScaleForPods {
		b = b.Watches(&corev1.Pod{}, r.podHandler())
	}
	return b.WithOptions(options()).Complete(quietShutdown(r))
}

// eventTypes for readability at call sites.
const (
	normal  = corev1.EventTypeNormal
	warning = corev1.EventTypeWarning
)
