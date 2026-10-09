package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// configRefIndex indexes VMClaims by the CloudInitConfig they use.
const configRefIndex = "spec.cloudInitConfigRef.name"

const (
	// createTimeout is how long a clone may take before the VM counts as failed.
	createTimeout = 30 * time.Minute
	// cloneGrace is how long a VMID recorded for a clone may stay free before the
	// clone counts as never started.
	cloneGrace = 30 * time.Second
	// maxCreating is how many VMs of one claim are created at the same time.
	maxCreating = 3
	// busyRequeue is how soon a claim with VMs in flight is checked again.
	busyRequeue = 5 * time.Second
	// shortTask bounds waits for quick tasks: uploads, resizes, stops.
	shortTask = 2 * time.Minute
	// minBackoff and maxBackoff bound the wait after a VM couldn't be created.
	minBackoff = 30 * time.Second
	maxBackoff = 10 * time.Minute
)

// minMemory is the smallest memory Proxmox gives a VM.
var minMemory = resource.MustParse("16Mi")

// VMClaimReconciler keeps the VMs of each VMClaim in line with its spec.
type VMClaimReconciler struct {
	client.Client
	Proxmox  ProxmoxAPI
	Recorder events.EventRecorder
	// ResyncPeriod is how often a claim is checked again when nothing changed in
	// Kubernetes, since Proxmox changes aren't watched.
	ResyncPeriod time.Duration
	// Pool is the Proxmox resource pool the operator's VMs go in.
	Pool string
	// VMIDs limits the VMIDs of new VMs; nil uses Proxmox's next free VMID.
	VMIDs *VMIDRange
	// ClusterID identifies this Kubernetes cluster in the VMs' descriptions.
	ClusterID string
	// Now returns the current time; tests replace it.
	Now func() time.Time

	mu       sync.Mutex
	tasks    map[int]string     // VMID → clone task, to explain failed clones
	isos     map[int]string     // VMID → cloud-init ISO volume, read before deletion
	backoffs map[string]backoff // claim → when creating VMs may be retried
}

type backoff struct {
	until time.Time
	delay time.Duration
}

// Reconcile brings one VMClaim's VMs in line with its spec.
func (r *VMClaimReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.mu.Lock()
	if r.tasks == nil {
		r.tasks, r.isos, r.backoffs = map[int]string{}, map[int]string{}, map[string]backoff{}
	}
	r.mu.Unlock()

	var claim v1alpha1.VMClaim
	if err := r.Get(ctx, req.NamespacedName, &claim); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	deleting := !claim.DeletionTimestamp.IsZero()
	if !deleting && controllerutil.AddFinalizer(&claim, v1alpha1.Finalizer) {
		if err := r.Update(ctx, &claim); err != nil {
			return ctrl.Result{}, err
		}
	}
	base := claim.DeepCopy()

	p := &pass{VMClaimReconciler: r, claim: &claim, deleting: deleting, vms: map[int]*observedVM{}, newVMs: map[string]v1alpha1.TemplateRef{}}
	configCond, problem, cic, err := r.check(ctx, &claim)
	if err != nil {
		p.setConditions(configCond, *problem)
		return ctrl.Result{}, errors.Join(err, r.patchStatus(ctx, &claim, base))
	}
	p.cic = cic
	if problem != nil {
		p.problem = problem
	}

	if err := p.observe(ctx); err != nil {
		p.setConditions(configCond, unknown(v1alpha1.ReasonProxmoxError, "%v", err))
		return ctrl.Result{}, errors.Join(err, r.patchStatus(ctx, &claim, base))
	}
	p.sync(ctx)
	p.scale(ctx)
	p.progress(ctx)
	p.setConditions(configCond, p.readyCondition())

	if err := r.patchStatus(ctx, &claim, base); err != nil {
		// Nothing was cloned: the VMIDs weren't recorded.
		return ctrl.Result{}, err
	}
	if len(p.newVMs) > 0 {
		base = claim.DeepCopy()
		if p.cloneNew(ctx) {
			p.setConditions(configCond, p.readyCondition())
			if err := r.patchStatus(ctx, &claim, base); err != nil {
				return ctrl.Result{}, err
			}
		}
	}

	if deleting && len(claim.Status.VMs) == 0 && len(p.vms) == 0 {
		controllerutil.RemoveFinalizer(&claim, v1alpha1.Finalizer)
		return ctrl.Result{}, r.Update(ctx, &claim)
	}
	return p.result(), errors.Join(p.errs...)
}

// patchStatus writes the claim's status, failing on a conflicting change so that a
// VMID is only cloned once its reservation is stored.
func (r *VMClaimReconciler) patchStatus(ctx context.Context, claim, base *v1alpha1.VMClaim) error {
	claim.Status.ObservedGeneration = claim.Generation
	return r.Status().Patch(ctx, claim, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// check returns the claim's CloudInitConfigReady condition and, when VMs can't be
// created, the Ready condition that says why. cic is set when its config is Ready.
// The error is set only when the request should be retried.
func (r *VMClaimReconciler) check(ctx context.Context, claim *v1alpha1.VMClaim) (metav1.Condition, *metav1.Condition, *v1alpha1.CloudInitConfig, error) {
	configCond := metav1.Condition{Type: v1alpha1.ConditionCloudInitConfigReady}
	setConfig := func(c metav1.Condition) {
		configCond.Status, configCond.Reason, configCond.Message = c.Status, c.Reason, c.Message
	}

	var cic v1alpha1.CloudInitConfig
	name := claim.Spec.CloudInitConfigRef.Name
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

	if msg := validateVMSpec(claim.Spec.VM); msg != "" {
		c := notReady(v1alpha1.ReasonInvalidSpec, "%s", msg)
		return configCond, &c, &cic, nil
	}

	if len(claim.Spec.Placement.Nodes) > 0 {
		nodes, err := r.Proxmox.Resources(ctx, proxmox.ResourceNode)
		if err != nil {
			c := unknown(v1alpha1.ReasonProxmoxError, "listing nodes: %v", err)
			return configCond, &c, &cic, err
		}
		var missing []string
		for _, want := range claim.Spec.Placement.Nodes {
			if !slices.ContainsFunc(nodes, func(n proxmox.Resource) bool { return n.Node == want }) {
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

// validateVMSpec returns what is wrong with vm, or "" when it's valid.
func validateVMSpec(vm v1alpha1.VMSpec) string {
	if vm.Memory.Cmp(minMemory) < 0 {
		return fmt.Sprintf("vm.memory %s is less than the 16Mi Proxmox requires", vm.Memory.String())
	}
	if vm.Memory.Value()%(1<<20) != 0 {
		return fmt.Sprintf("vm.memory %s is not a whole number of MiB", vm.Memory.String())
	}
	if vm.DiskSize != nil && vm.DiskSize.Value()%(1<<20) != 0 {
		return fmt.Sprintf("vm.diskSize %s is not a whole number of MiB", vm.DiskSize.String())
	}
	return ""
}

func (r *VMClaimReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *VMClaimReconciler) event(claim *v1alpha1.VMClaim, eventType, reason, format string, args ...any) {
	if r.Recorder != nil {
		r.Recorder.Eventf(claim, nil, eventType, reason, reason, format, args...)
	}
}

// claimsForConfig maps a CloudInitConfig to the VMClaims that use it.
func (r *VMClaimReconciler) claimsForConfig(ctx context.Context, obj client.Object) []reconcile.Request {
	var claims v1alpha1.VMClaimList
	if err := r.List(ctx, &claims, client.MatchingFields{configRefIndex: obj.GetName()}); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "listing the VMClaims of a CloudInitConfig", "cloudInitConfig", obj.GetName())
		return nil
	}
	reqs := make([]reconcile.Request, 0, len(claims.Items))
	for _, c := range claims.Items {
		reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: c.Name}})
	}
	return reqs
}

// SetupWithManager registers the reconciler.
func (r *VMClaimReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &v1alpha1.VMClaim{}, configRefIndex, func(obj client.Object) []string {
		return []string{obj.(*v1alpha1.VMClaim).Spec.CloudInitConfigRef.Name}
	}); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		// Status updates don't change the generation, so they don't trigger a pass.
		// A claim being deleted always does, so its VMs are deleted promptly.
		For(&v1alpha1.VMClaim{}, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{},
			predicate.NewPredicateFuncs(func(o client.Object) bool { return !o.GetDeletionTimestamp().IsZero() }),
		))).
		// A config's status matters too: claims wait for it to be Ready.
		Watches(&v1alpha1.CloudInitConfig{}, handler.EnqueueRequestsFromMapFunc(r.claimsForConfig)).
		Named("vmclaim").
		Complete(r)
}

// eventTypes for readability at call sites.
const (
	normal  = corev1.EventTypeNormal
	warning = corev1.EventTypeWarning
)
