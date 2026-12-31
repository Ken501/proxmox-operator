package controller

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/ansible"
)

const (
	// maxRunHosts is how many hosts one run configures. Their results must fit in a
	// container's termination message (4 KiB).
	maxRunHosts = 40
	// maxRuns is how many runs of a HostConfig go on at the same time. Each is a pod with Ansible.
	maxRuns = 3
	// hostRetry is how long a failed host waits before it's configured again.
	hostRetry = 10 * time.Minute
	// nodeRequeue is how often nodes that aren't Ready yet are checked.
	nodeRequeue = 15 * time.Second
	// podRequeue is how soon a run whose pod hasn't started is checked again.
	podRequeue = 15 * time.Second
	// conflictRequeue is how soon a pass on an outdated copy of an object is repeated.
	conflictRequeue = time.Second
	// defaultMaxUnavailable matches the default of spec.rollout.maxUnavailable.
	defaultMaxUnavailable = "1"
	// rolloutSettle is how long a rollout waits after a run: Kubernetes takes up to 50 seconds
	// to notice that a kubelet stopped, and calls its node Ready until then.
	rolloutSettle = time.Minute
	// defaultRunTimeout matches spec.timeout's default.
	defaultRunTimeout = 30 * time.Minute
)

// hostConfigLabel names the HostConfig on the objects of its runs.
const hostConfigLabel = "pvekit.dev/hostconfig"

// The Secret with the key of the configuration hashes, in the operator's namespace. The
// operator creates it once.
const (
	hashKeySecret = "proxmox-operator-hash-key" //nolint:gosec // a name, not a credential
	hashKeyField  = "key"
	hashKeySize   = 32
)

// HostConfigReconciler configures the hosts of each HostConfig by running Ansible in
// Jobs, and joins them to the cluster.
type HostConfigReconciler struct {
	client.Client
	// Reader reads Secrets, ConfigMaps, Pods and Nodes without caching them.
	Reader   client.Reader
	Recorder events.EventRecorder
	// Namespace is the operator's: the runs and the objects a HostConfig names are in it.
	Namespace string
	// Image is the Ansible image of the Jobs, unless a HostConfig has its own.
	Image string
	// Scheduling is where the Jobs may run.
	Scheduling JobScheduling
	// JobPod is how the Jobs get their image, and what they may use.
	JobPod JobPod
	// KubernetesPackages is where hosts install Kubernetes from when their HostConfig doesn't say;
	// nil for the Kubernetes project's server.
	KubernetesPackages *v1alpha1.KubernetesPackages
	// Proxy is what hosts install packages through when their HostConfig doesn't say; nil for none.
	Proxy *v1alpha1.Proxy
	// Images is where hosts get images from when their HostConfig doesn't say; nil for the registries.
	Images *v1alpha1.ImageSources
	// ServerVersion returns the API server's version, for example v1.36.0.
	ServerVersion func() (string, error)
	// KubernetesVersions finds the versions for `versions.kubernetes: Latest`. Without it, the
	// operator doesn't look for any.
	KubernetesVersions KubernetesVersions
	// CheckInterval is how often it does.
	CheckInterval time.Duration
	// OwnSecrets are Secrets that the operator itself runs with, such as the Proxmox
	// token. No HostConfig may copy them to a host.
	OwnSecrets []string
	// DrainTimeout is how long the pods of a node may take to leave before the node's host is
	// configured with those that are left; 0 when the operator may not drain nodes.
	DrainTimeout time.Duration
	// PodName is the operator's own pod, which it never evicts.
	PodName string
	// ResyncPeriod is how often a HostConfig is checked again when nothing changed.
	ResyncPeriod time.Duration
	// Now returns the current time; tests replace it.
	Now func() time.Time

	// oneRun is set when the CRD can't store more than one run.
	oneRun atomic.Bool
	// otherMinor is since when the API server has another minor version than the chosen one, by
	// the UID of the HostConfig.
	otherMinor sync.Map
}

// JobPod are settings of the Jobs' pods, from the Helm values under hostConfigs.
type JobPod struct {
	ImagePullPolicy  corev1.PullPolicy             `json:"imagePullPolicy,omitempty"`
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`
	Resources        corev1.ResourceRequirements   `json:"resources,omitempty"`
	// AllowedImages are the images that HostConfigs may choose. One that ends in * allows all
	// that begin with the rest.
	AllowedImages []string `json:"allowedImages,omitempty"`
}

// allows tells whether HostConfigs may choose an image.
func (j JobPod) allows(image string) bool {
	return slices.ContainsFunc(j.AllowedImages, func(a string) bool {
		if begin, ok := strings.CutSuffix(a, "*"); ok {
			return strings.HasPrefix(image, begin)
		}
		return image == a
	})
}

// Validate finds mistakes that would otherwise only show when a Job is created.
func (j JobPod) Validate() error {
	switch j.ImagePullPolicy {
	case "", corev1.PullAlways, corev1.PullIfNotPresent, corev1.PullNever:
	default:
		return fmt.Errorf("imagePullPolicy %q: use Always, IfNotPresent or Never", j.ImagePullPolicy)
	}
	for _, a := range j.AllowedImages {
		if a == "" || strings.Contains(strings.TrimSuffix(a, "*"), "*") {
			return fmt.Errorf("allowedImages: %q: write an image, or its beginning and one * at the end", a)
		}
	}
	for name, limit := range j.Resources.Limits {
		if request, ok := j.Resources.Requests[name]; ok && request.Cmp(limit) > 0 {
			return fmt.Errorf("resources: the %s request %s is above the limit %s", name, request.String(), limit.String())
		}
	}
	return nil
}

// JobScheduling is where Jobs may run: the operator's own node selector and
// tolerations, so that they can run on the control plane when there is no other node.
type JobScheduling struct {
	NodeSelector map[string]string   `json:"nodeSelector,omitempty"`
	Tolerations  []corev1.Toleration `json:"tolerations,omitempty"`
}

// problem is a condition that keeps a HostConfig from running until something else
// changes. It isn't an error of the operator.
type problem struct{ reason, message string }

func (p *problem) Error() string { return p.message }

func problemf(reason, format string, args ...any) error {
	return &problem{reason, fmt.Sprintf(format, args...)}
}

// waitingForKeys is the message of a host whose VM is Ready, but whose SSH host keys the operator
// still asks for.
const waitingForKeys = "waiting for the VM's SSH host keys"

// waitingForTurn begins the message of a host that spec.rollout keeps out of a run.
const waitingForTurn = "waits for its turn"

// inputs is a HostConfig with everything it refers to.
type inputs struct {
	hosts []ansible.Host
	// down are hosts whose VM isn't Ready, for example because it restarts. They keep
	// their status, but aren't configured until the VM is back.
	down map[string]bool
	// keyless are hosts whose VM is Ready, but whose SSH host keys the operator still asks for.
	keyless   map[string]bool
	pool      *v1alpha1.VMNodePool
	playbooks []string
	hash      string
	// oldHash is what releases before the hash had a key recorded for this configuration.
	oldHash string
	// proxy is the URL, with its login, that the hosts install packages through; empty for none.
	proxy string
}

// current reports whether hash is the one of this configuration.
func (in *inputs) current(hash string) bool { return hash == in.hash || hash == in.oldHash }

// Reconcile starts, follows and records the runs of one HostConfig.
func (r *HostConfigReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var hc v1alpha1.HostConfig
	if err := r.Get(ctx, req.NamespacedName, &hc); apierrors.IsNotFound(err) {
		return ctrl.Result{}, r.reopenOrphans(ctx)
	} else if err != nil {
		return ctrl.Result{}, err
	}
	if !hc.DeletionTimestamp.IsZero() {
		r.otherMinor.Delete(hc.UID)
		return ctrl.Result{}, nil // its Jobs and Secrets are garbage collected
	}

	before := slices.Clone(hc.Status.Conditions)
	after, cond, err := r.reconcile(ctx, &hc)
	if apierrors.IsConflict(err) {
		// The cache is behind: start over with the current object.
		return ctrl.Result{RequeueAfter: conflictRequeue}, nil
	}
	var p *problem
	if errors.As(err, &p) {
		cond, after, err = notReady(p.reason, "%s", p.message), min(time.Minute, r.ResyncPeriod), nil
		if p.reason == v1alpha1.ReasonRunning {
			after = podRequeue
		}
	}
	if err != nil {
		cond = unknown(v1alpha1.ReasonRunError, "%v", err)
	} else if isPaused(&hc) {
		cond = pausedCondition(cond)
	}
	cond.Type = v1alpha1.ConditionReady
	cond.ObservedGeneration = hc.Generation
	meta.SetStatusCondition(&hc.Status.Conditions, cond)
	if err == nil || hc.Status.ObservedGeneration != 0 {
		// Until the first pass works, the next one looks for leftover cordons again.
		hc.Status.ObservedGeneration = hc.Generation
	}
	configured := 0
	for _, h := range hc.Status.Hosts {
		if h.State == v1alpha1.HostConfigured {
			configured++
		}
	}
	hc.Status.Summary = fmt.Sprintf("%d/%d", configured, len(hc.Status.Hosts))
	// An update, not a patch: a pass on a stale copy conflicts and is retried.
	uerr := r.Status().Update(ctx, &hc)
	if apierrors.IsNotFound(uerr) {
		return ctrl.Result{}, nil // deleted meanwhile
	}
	if apierrors.IsConflict(uerr) && err == nil {
		return ctrl.Result{RequeueAfter: conflictRequeue}, nil
	} else if uerr != nil || err != nil {
		return ctrl.Result{}, errors.Join(err, uerr)
	}
	logConditions(ctx, before, hc.Status.Conditions)
	return ctrl.Result{RequeueAfter: after}, nil
}

func (r *HostConfigReconciler) reconcile(ctx context.Context, hc *v1alpha1.HostConfig) (time.Duration, metav1.Condition, error) {
	var none metav1.Condition
	if hc.Status.ObservedGeneration == 0 {
		// One of the same name may have been deleted a moment ago.
		if err := r.reopenOrphans(ctx); err != nil {
			return 0, none, err
		}
	}
	r.followLatest(ctx, hc)
	lost, err := r.followRuns(ctx, hc)
	if err != nil {
		return 0, none, err
	}
	in, err := r.resolve(ctx, hc)
	if err != nil {
		return 0, none, err
	}
	for _, run := range lost {
		if isPaused(hc) {
			break
		}
		// The Job was recorded but never created, or was deleted by hand.
		if in.current(run.ConfigHash) {
			err = r.createRun(ctx, hc, in, run)
		} else {
			err = r.endRun(ctx, hc, run)
		}
		if err != nil {
			return 0, none, err
		}
	}
	if err := r.reopenGone(ctx, hc, in); err != nil {
		return 0, none, err
	}
	r.syncHosts(hc, in)
	if !isPaused(hc) {
		if err := r.reopenDone(ctx, hc); err != nil {
			return 0, none, err
		}
	}
	if !isPaused(hc) {
		if hc.Status.CurrentRun == nil {
			if err := r.takeTurns(ctx, hc, in); err != nil {
				return 0, none, err
			}
		}
		if err := r.startRun(ctx, hc, in); err != nil {
			return 0, none, err
		}
	}
	after, cond, err := r.summarize(ctx, hc)
	if slices.ContainsFunc(hc.Status.Hosts, func(h v1alpha1.HostStatus) bool { return h.DrainStartedAt != nil && h.State != v1alpha1.HostFailed }) {
		after = min(after, nodeRequeue)
	}
	return after, cond, err
}

// poolHosts adds the VMs of the node pool that hc refers to.
func (r *HostConfigReconciler) poolHosts(ctx context.Context, hc *v1alpha1.HostConfig, in *inputs) error {
	ref := hc.Spec.VMNodePoolRef
	if ref == nil {
		return nil
	}
	var pool v1alpha1.VMNodePool
	if err := r.Get(ctx, types.NamespacedName{Name: ref.Name}, &pool); apierrors.IsNotFound(err) {
		return problemf(v1alpha1.ReasonVMNodePoolNotFound, "VMNodePool %q doesn't exist", ref.Name)
	} else if err != nil {
		return err
	}
	in.pool = &pool
	for _, vm := range pool.Status.VMs {
		// A VM that replaced one of the same name (vmNames) was never configured.
		hc.Status.Hosts = slices.DeleteFunc(hc.Status.Hosts, func(h v1alpha1.HostStatus) bool {
			return h.Name == vm.Name && h.LastRunTime != nil && vm.CreatedAt != nil && h.LastRunTime.Before(vm.CreatedAt)
		})
		known := slices.ContainsFunc(hc.Status.Hosts, func(h v1alpha1.HostStatus) bool { return h.Name == vm.Name })
		if vm.Phase == v1alpha1.VMPhaseDeleting || len(vm.Addresses) == 0 {
			continue
		}
		if ready := vm.Phase == v1alpha1.VMPhaseReady; ready || known {
			in.keyless[vm.Name] = ready && len(vm.HostKeys) == 0 && vm.HostKeysMessage == ""
			in.down[vm.Name] = !ready || in.keyless[vm.Name]
			address := vm.Addresses[0]
			// Keep the known address while the VM still has it: others may come and go
			for _, h := range hc.Status.Hosts {
				if h.Name == vm.Name && slices.Contains(vm.Addresses, h.Address) {
					address = h.Address
				}
			}
			labels := vmLabels(&pool, vm, sizeOf(&pool, &vm))
			host := ansible.Host{Name: vm.Name, Address: address, Port: 22, Labels: formatLabels(labels), InstanceID: initialName(vm), HostKeys: vm.HostKeys}
			if len(vm.ExtraAddresses) > 0 {
				host.NodeIP = address // the kubelet could take any of them
			}
			in.hosts = append(in.hosts, host)
		}
	}
	return nil
}

// resolve reads what hc refers to: its hosts, playbooks and Secrets.
func (r *HostConfigReconciler) resolve(ctx context.Context, hc *v1alpha1.HostConfig) (*inputs, error) {
	if drainsHosts(hc) && r.DrainTimeout <= 0 {
		return nil, problemf(v1alpha1.ReasonInvalidSpec, "rollout.drain: the operator may not drain nodes; set the Helm value drainNodes to true, and drainTimeout to more than 0")
	}
	if image := r.imageOf(hc); image != r.Image && !r.JobPod.allows(image) {
		return nil, problemf(v1alpha1.ReasonImageNotAllowed, "the image %s isn't allowed: add it to the Helm value hostConfigs.allowedImages, or remove job.image", image)
	}
	in := &inputs{down: map[string]bool{}, keyless: map[string]bool{}}
	for _, h := range hc.Spec.Hosts {
		in.hosts = append(in.hosts, ansible.Host{Name: h.Name, Address: h.Address, Port: h.Port})
	}
	if err := r.poolHosts(ctx, hc, in); err != nil {
		return nil, err
	}

	if _, err := r.secretKey(ctx, hc.Spec.SSH.PrivateKeySecretRef.Name, sshKeyOf(hc)); err != nil {
		return nil, err
	}
	var err error
	if in.proxy, err = r.proxyURL(ctx, r.proxyOf(hc)); err != nil {
		return nil, err
	}
	var config bytes.Buffer
	enc := json.NewEncoder(&config)
	if ref := hc.Spec.VariablesSecretRef; ref != nil {
		v, err := r.secretKey(ctx, ref.Name, ref.Key)
		if err != nil {
			return nil, err
		}
		_ = enc.Encode(sha256.Sum256(v))
	}
	for _, f := range hc.Spec.Files {
		var content []byte
		var err error
		if ref := f.SecretRef; ref != nil {
			content, err = r.secretKey(ctx, ref.Name, ref.Key)
		} else {
			var text string
			text, err = r.configMapKey(ctx, f.ConfigMapRef.Name, f.ConfigMapRef.Key)
			content = []byte(text)
		}
		if err != nil {
			return nil, err
		}
		_ = enc.Encode([]any{f.Path, f.Owner, f.Group, f.Mode, sha256.Sum256(content)})
	}
	for _, p := range hc.Spec.Playbooks {
		text := p.Inline
		if ref := p.ConfigMapRef; ref != nil {
			var err error
			if text, err = r.configMapKey(ctx, ref.Name, ref.Key); err != nil {
				return nil, err
			}
		}
		in.playbooks = append(in.playbooks, text)
	}
	// What makes a host's configuration out of date: not the login or the timeout.
	_ = enc.Encode([]any{in.playbooks, hc.Spec.Variables, hc.Spec.KubeadmJoin, hc.Annotations[v1alpha1.RerunAnnotation]})
	if hc.Spec.K3sJoin != nil { // apart, so that the others keep their hash
		_ = enc.Encode(hc.Spec.K3sJoin)
	}
	if hc.Spec.RKE2Join != nil {
		_ = enc.Encode(hc.Spec.RKE2Join)
	}
	key, err := hashKey(ctx, r.Reader, r.Client, r.Namespace)
	if err != nil {
		return nil, err
	}
	// The hash is in the status. With a key, nobody can check guesses of a Secret against it.
	mac := hmac.New(sha256.New, key)
	mac.Write(config.Bytes())
	in.hash = hex.EncodeToString(mac.Sum(nil))[:12]
	old := sha256.Sum256(config.Bytes())
	in.oldHash = hex.EncodeToString(old[:])[:12]
	return in, nil
}

// hashKey returns the key of the configuration hashes, and creates it when it doesn't exist.
func hashKey(ctx context.Context, reader client.Reader, writer client.Writer, namespace string) ([]byte, error) {
	name := types.NamespacedName{Namespace: namespace, Name: hashKeySecret}
	var s corev1.Secret
	err := reader.Get(ctx, name, &s)
	if apierrors.IsNotFound(err) {
		key := make([]byte, hashKeySize)
		_, _ = rand.Read(key) // never fails
		s = corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: hashKeySecret, Labels: map[string]string{"app.kubernetes.io/managed-by": "proxmox-operator"}},
			Data:       map[string][]byte{hashKeyField: key},
		}
		if err = writer.Create(ctx, &s); apierrors.IsAlreadyExists(err) {
			err = reader.Get(ctx, name, &s)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the key of the configuration hashes: %w", err)
	}
	if len(s.Data[hashKeyField]) < hashKeySize {
		// Not replaced: that would configure every host again.
		return nil, problemf(v1alpha1.ReasonSecretNotFound, "Secret %s has no usable %q; restore it, or delete it to configure all hosts again with a new one", name, hashKeyField)
	}
	return s.Data[hashKeyField], nil
}

// imageOf is the Ansible image of hc's Jobs.
func (r *HostConfigReconciler) imageOf(hc *v1alpha1.HostConfig) string {
	if j := hc.Spec.Job; j != nil && j.Image != "" {
		return j.Image
	}
	return r.Image
}

func sshKeyOf(hc *v1alpha1.HostConfig) string {
	if k := hc.Spec.SSH.PrivateKeySecretRef.Key; k != "" {
		return k
	}
	return corev1.SSHAuthPrivateKey
}

func (r *HostConfigReconciler) secretKey(ctx context.Context, name, key string) ([]byte, error) {
	if name == hashKeySecret || slices.Contains(r.OwnSecrets, name) {
		return nil, problemf(v1alpha1.ReasonSecretNotAllowed, "Secret %s/%s belongs to the operator itself; HostConfigs can't use it", r.Namespace, name)
	}
	var s corev1.Secret
	err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: name}, &s)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	if err != nil || len(s.Data[key]) == 0 {
		return nil, problemf(v1alpha1.ReasonSecretNotFound, "Secret %s/%s with the key %q doesn't exist", r.Namespace, name, key)
	}
	return s.Data[key], nil
}

func (r *HostConfigReconciler) configMapKey(ctx context.Context, name, key string) (string, error) {
	var cm corev1.ConfigMap
	err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: name}, &cm)
	if client.IgnoreNotFound(err) != nil {
		return "", err
	}
	if err != nil || cm.Data[key] == "" {
		return "", problemf(v1alpha1.ReasonConfigMapNotFound, "ConfigMap %s/%s with the key %q doesn't exist", r.Namespace, name, key)
	}
	return cm.Data[key], nil
}

// syncHosts makes status.hosts list exactly the resolved hosts, and marks the ones
// whose configuration changed, or that may be another machine, as Pending.
func (r *HostConfigReconciler) syncHosts(hc *v1alpha1.HostConfig, in *inputs) {
	hosts := make([]v1alpha1.HostStatus, 0, len(in.hosts))
	for _, h := range in.hosts {
		st := v1alpha1.HostStatus{Name: h.Name, Address: h.Address, State: v1alpha1.HostPending}
		if in.keyless[h.Name] {
			st.Message = waitingForKeys
		}
		i := slices.IndexFunc(hc.Status.Hosts, func(s v1alpha1.HostStatus) bool { return s.Name == h.Name })
		if i >= 0 {
			old := hc.Status.Hosts[i]
			st.DrainStartedAt = old.DrainStartedAt
			running := old.State == v1alpha1.HostRunning && inRun(hc, h.Name)
			sameAddress := old.Address == h.Address
			// A pool's VM keeps its name for life, so a new DHCP lease changes nothing on
			// it. A listed host at another address may be another machine.
			sameHost := sameAddress || in.pool != nil
			// A host that waits for another configuration has the one it had, and needs no run
			// when the change is taken back.
			configured := sameHost && (old.State == v1alpha1.HostConfigured || old.State == v1alpha1.HostPending && old.LastRunTime != nil)
			waiting := old.State == v1alpha1.HostFailed && sameAddress && (isPaused(hc) || !r.retryDue(old))
			if running || (in.current(old.ConfigHash) && (configured || waiting)) {
				st = old
				if !running {
					st.Address, st.ConfigHash = h.Address, in.hash
				}
				if st.State == v1alpha1.HostPending {
					st.State, st.Message = v1alpha1.HostConfigured, ""
				}
			} else if sameHost {
				st.LastRunTime = old.LastRunTime
				if old.State == v1alpha1.HostConfigured || old.State == v1alpha1.HostPending {
					st.ConfigHash = old.ConfigHash
				}
				if hc.Spec.Rollout != nil && waitsForTurn(old) && !in.down[h.Name] {
					st.Message = old.Message
				}
			}
		}
		if st.State == v1alpha1.HostPending && st.Message == "" && inRun(hc, h.Name) {
			st.Message = "waits until an earlier run on it has ended"
		}
		hosts = append(hosts, st)
	}
	hc.Status.Hosts = hosts
}

// inRun reports whether a run that goes on includes a host. One that isn't Running was removed
// meanwhile and is back: it may be another machine now, so the run's result isn't its own.
func inRun(hc *v1alpha1.HostConfig, host string) bool {
	return slices.ContainsFunc(runsOf(hc), func(run v1alpha1.HostConfigRun) bool { return slices.Contains(run.Hosts, host) })
}

func (r *HostConfigReconciler) retryDue(h v1alpha1.HostStatus) bool {
	return h.LastRunTime == nil || !r.now().Before(h.LastRunTime.Add(hostRetry))
}

// waitsForTurn tells whether a host is Pending because of spec.rollout.
func waitsForTurn(h v1alpha1.HostStatus) bool {
	return h.State == v1alpha1.HostPending && strings.HasPrefix(h.Message, waitingForTurn)
}

// takeTurns decides which hosts spec.rollout lets into the next run, and says on the others that
// they wait. New hosts, and those whose last run failed, always may.
func (r *HostConfigReconciler) takeTurns(ctx context.Context, hc *v1alpha1.HostConfig, in *inputs) error {
	if hc.Spec.Rollout == nil {
		return nil
	}
	var changed, unavailable []*v1alpha1.HostStatus // changed ones worked with an earlier configuration
	var failed []string
	for i := range hc.Status.Hosts {
		h := &hc.Status.Hosts[i]
		if h.State == v1alpha1.HostPending && h.LastRunTime != nil && h.ConfigHash != "" && !in.down[h.Name] {
			changed = append(changed, h)
		}
	}
	if len(changed) == 0 {
		return nil // don't ask for the nodes
	}
	for i := range hc.Status.Hosts {
		h := &hc.Status.Hosts[i]
		if h.LastRunTime == nil {
			continue
		}
		if h.State == v1alpha1.HostFailed || h.State == v1alpha1.HostPending && h.ConfigHash == "" {
			failed = append(failed, h.Name)
		}
		available := !in.down[h.Name]
		if available && joinsCluster(hc) {
			ready, err := r.nodeReady(ctx, h.Name)
			if err != nil {
				return err
			}
			available = ready && r.now().Sub(h.LastRunTime.Time) >= rolloutSettle
		}
		if !available {
			unavailable = append(unavailable, h)
		}
	}
	var wait string
	var chosen []*v1alpha1.HostStatus
	stays := map[string]string{} // why hosts keep their pods, and with them their configuration
	if len(failed) > 0 {
		wait = ": the last run failed on " + list(failed, ", ")
	} else {
		most := budgetNodes(cmp.Or(hc.Spec.Rollout.MaxUnavailable, defaultMaxUnavailable), len(hc.Status.Hosts))
		// A host that isn't available already comes first: it takes nothing more away. Then
		// those that are being drained.
		order := func(h *v1alpha1.HostStatus) int {
			switch {
			case slices.Contains(unavailable, h):
				return 0
			case h.DrainStartedAt != nil:
				return 1
			}
			return 2
		}
		slices.SortStableFunc(changed, func(a, b *v1alpha1.HostStatus) int { return order(a) - order(b) })
		down, others := most, max(0, most-len(unavailable))
		for _, h := range changed {
			room := &others
			if order(h) == 0 {
				room = &down
			}
			if *room == 0 {
				continue
			}
			if drainsHosts(hc) {
				why, err := r.keepsPods(ctx, h.Name)
				if err != nil {
					return err
				}
				if why != "" {
					stays[h.Name] = why
					continue
				}
			}
			*room--
			chosen = append(chosen, h)
		}
		if len(chosen) == 0 && len(unavailable) > 0 {
			var names []string
			for _, h := range unavailable {
				names = append(names, h.Name)
			}
			wait = ": not available, or configured a moment ago: " + list(names, ", ")
		}
	}
	names := make([]string, 0, len(chosen))
	for _, h := range chosen {
		names = append(names, h.Name)
	}
	for _, h := range changed {
		h.Message = ""
		if slices.Contains(names, h.Name) {
			continue
		}
		h.Message = waitingForTurn + wait
		if why := stays[h.Name]; why != "" {
			h.Message = waitingForTurn + ": " + why
		}
		if h.DrainStartedAt != nil {
			if err := r.reopen(ctx, hc, h); err != nil {
				return err
			}
		}
	}
	if !drainsHosts(hc) || len(names) == 0 {
		return nil
	}
	left, err := r.drainHosts(ctx, hc, names)
	if err != nil || left == "" {
		return err
	}
	for i := range hc.Status.Hosts {
		// They get one run together, so they wait for each other.
		if h := &hc.Status.Hosts[i]; slices.Contains(names, h.Name) || h.Message == waitingForTurn {
			h.Message = waitingForTurn + ": " + left
		}
	}
	return nil
}

// runsOf returns the runs in progress, the oldest first.
func runsOf(hc *v1alpha1.HostConfig) []v1alpha1.HostConfigRun {
	if hc.Status.CurrentRun == nil {
		return nil
	}
	return append([]v1alpha1.HostConfigRun{*hc.Status.CurrentRun}, hc.Status.MoreRuns...)
}

// setRuns keeps CurrentRun set as long as there is a run.
func setRuns(hc *v1alpha1.HostConfig, runs []v1alpha1.HostConfigRun) {
	hc.Status.CurrentRun, hc.Status.MoreRuns = nil, nil
	if len(runs) > 0 {
		hc.Status.CurrentRun = &runs[0]
	}
	if len(runs) > 1 {
		hc.Status.MoreRuns = runs[1:]
	}
}

// startRun records a run for the pending hosts, then creates it. Recording first
// means that a crash in between is picked up instead of forgotten.
//
// While another run is going on, only hosts that never had one get a run of their own: spec.rollout
// counts the others. They wait until no run is going on, so none starts while one of them could.
func (r *HostConfigReconciler) startRun(ctx context.Context, hc *v1alpha1.HostConfig, in *inputs) error {
	runs := runsOf(hc)
	if len(runs) >= maxRuns || len(runs) > 0 && r.oneRun.Load() {
		return nil
	}
	if len(runs) > 0 && slices.ContainsFunc(hc.Status.Hosts, func(h v1alpha1.HostStatus) bool {
		return h.State == v1alpha1.HostPending && h.LastRunTime != nil && !in.down[h.Name]
	}) {
		return nil
	}
	run := v1alpha1.HostConfigRun{ConfigHash: in.hash}
	for i := range hc.Status.Hosts {
		h := &hc.Status.Hosts[i]
		if h.State == v1alpha1.HostPending && !in.down[h.Name] && !waitsForTurn(*h) && !inRun(hc, h.Name) && len(run.Hosts) < maxRunHosts {
			h.State = v1alpha1.HostRunning
			run.Hosts = append(run.Hosts, h.Name)
		}
	}
	if len(run.Hosts) == 0 {
		return nil
	}
	if joinsCluster(hc) {
		run.BootstrapTokenID = randomString(6)
	}
	hc.Status.Runs++
	run.JobName = fmt.Sprintf("hostconfig-%s-%d", hc.Name, hc.Status.Runs)
	setRuns(hc, append(runs, run))
	if err := r.Status().Update(ctx, hc); err != nil {
		return err
	}
	if len(runs) > 0 {
		if kept, err := r.kept(ctx, hc, run); err != nil || !kept {
			return err
		}
	}
	return r.createRun(ctx, hc, in, run)
}

// kept reports whether the API server stored a further run. With the CRD of an earlier version,
// which `helm upgrade` leaves in place, it drops the field: the run would be forgotten, and its
// hosts would get another one while it's going on.
func (r *HostConfigReconciler) kept(ctx context.Context, hc *v1alpha1.HostConfig, run v1alpha1.HostConfigRun) (bool, error) {
	var stored v1alpha1.HostConfig
	if err := r.Reader.Get(ctx, client.ObjectKeyFromObject(hc), &stored); err != nil {
		return false, err
	}
	if slices.ContainsFunc(runsOf(&stored), func(s v1alpha1.HostConfigRun) bool { return s.JobName == run.JobName }) {
		return true, nil
	}
	r.oneRun.Store(true)
	ctrl.LoggerFrom(ctx).Info("the CRD of HostConfigs is from an earlier version, so new hosts wait for the current run to end: apply the chart's CRDs, then restart the operator")
	setRuns(hc, slices.DeleteFunc(runsOf(hc), func(s v1alpha1.HostConfigRun) bool { return s.JobName == run.JobName }))
	for i := range hc.Status.Hosts {
		if h := &hc.Status.Hosts[i]; slices.Contains(run.Hosts, h.Name) {
			h.State = v1alpha1.HostPending
		}
	}
	return false, nil
}

// createRun creates a run's bootstrap token, files and Job.
func (r *HostConfigReconciler) createRun(ctx context.Context, hc *v1alpha1.HostConfig, in *inputs, run v1alpha1.HostConfigRun) error {
	spec := ansible.Run{
		User:       hc.Spec.SSH.User,
		KnownHosts: hc.Spec.SSH.KnownHosts,
		Playbooks:  in.playbooks,
		Variables:  hc.Spec.Variables,
	}
	for _, f := range hc.Spec.Files {
		spec.HostFiles = append(spec.HostFiles, ansible.HostFile{Path: f.Path, Owner: f.Owner, Group: f.Group, Mode: f.Mode})
	}
	for _, h := range in.hosts {
		if slices.Contains(run.Hosts, h.Name) {
			spec.Hosts = append(spec.Hosts, h)
		}
	}
	timeout := defaultRunTimeout
	if hc.Spec.Timeout != nil {
		timeout = hc.Spec.Timeout.Duration
	}
	if joinsCluster(hc) {
		join, err := r.join(ctx, hc, in, run, timeout)
		if err != nil {
			return err
		}
		spec.Join = join
	}
	data, err := ansible.Files(spec)
	if err != nil {
		return err
	}
	files := &corev1.Secret{ObjectMeta: r.runMeta(hc, r.Namespace, run.JobName), Data: data}
	if err := r.replace(ctx, files); err != nil {
		return err
	}
	job := r.job(hc, run, timeout)
	if err := r.Create(ctx, job); apierrors.IsAlreadyExists(err) {
		if _, err := r.runJob(ctx, hc, run); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("creating Job %s: %w", job.Name, err)
	}
	r.event(withJob(ctx, run), hc, normal, "RunStarted", "Job %s configures %s", job.Name, list(run.Hosts, ", "))
	return nil
}

func (r *HostConfigReconciler) runMeta(hc *v1alpha1.HostConfig, namespace, name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Namespace: namespace,
		Name:      name,
		Labels:    map[string]string{hostConfigLabel: hc.Name, "app.kubernetes.io/managed-by": "proxmox-operator"},
		OwnerReferences: []metav1.OwnerReference{
			*metav1.NewControllerRef(hc, v1alpha1.GroupVersion.WithKind("HostConfig")),
		},
	}
}

// replace creates a Secret, in place of one an interrupted pass left behind.
func (r *HostConfigReconciler) replace(ctx context.Context, s *corev1.Secret) error {
	err := r.Create(ctx, s.DeepCopy())
	if apierrors.IsAlreadyExists(err) {
		if err := r.Delete(ctx, s.DeepCopy()); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("replacing Secret %s/%s: %w", s.Namespace, s.Name, err)
		}
		err = r.Create(ctx, s.DeepCopy())
	}
	if err != nil {
		return fmt.Errorf("creating Secret %s/%s: %w", s.Namespace, s.Name, err)
	}
	return nil
}

// job is the Job of a run. Its pod meets the restricted Pod Security
// Standard and has no access to the Kubernetes API.
func (r *HostConfigReconciler) job(hc *v1alpha1.HostConfig, run v1alpha1.HostConfigRun, timeout time.Duration) *batchv1.Job {
	m := r.runMeta(hc, r.Namespace, run.JobName)
	secret := func(name string, items ...corev1.KeyToPath) corev1.VolumeSource {
		return corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name, Items: items, DefaultMode: ptrTo(int32(0o440))}}
	}
	volumes := []corev1.Volume{
		{Name: "run", VolumeSource: secret(m.Name)},
		{Name: "ssh", VolumeSource: secret(hc.Spec.SSH.PrivateKeySecretRef.Name, corev1.KeyToPath{Key: sshKeyOf(hc), Path: ansible.KeyFile})},
		{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}
	mounts := []corev1.VolumeMount{
		{Name: "run", MountPath: ansible.RunDir, ReadOnly: true},
		{Name: "run", MountPath: "/etc/passwd", SubPath: ansible.PasswdFile, ReadOnly: true},
		{Name: "ssh", MountPath: ansible.SSHDir, ReadOnly: true},
		{Name: "tmp", MountPath: "/tmp"},
	}
	if ref := hc.Spec.VariablesSecretRef; ref != nil {
		volumes = append(volumes, corev1.Volume{Name: "variables", VolumeSource: secret(ref.Name, corev1.KeyToPath{Key: ref.Key, Path: ansible.VariablesFile})})
		mounts = append(mounts, corev1.VolumeMount{Name: "variables", MountPath: ansible.VariablesDir, ReadOnly: true})
	}
	if len(hc.Spec.Files) > 0 {
		var sources []corev1.VolumeProjection
		for i, f := range hc.Spec.Files {
			var p corev1.VolumeProjection
			if ref := f.SecretRef; ref != nil {
				p.Secret = &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: ref.Name}, Items: []corev1.KeyToPath{{Key: ref.Key, Path: ansible.FileName(i)}}}
			} else {
				p.ConfigMap = &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: f.ConfigMapRef.Name}, Items: []corev1.KeyToPath{{Key: f.ConfigMapRef.Key, Path: ansible.FileName(i)}}}
			}
			sources = append(sources, p)
		}
		volumes = append(volumes, corev1.Volume{Name: "files", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: sources, DefaultMode: ptrTo(int32(0o440))}}})
		mounts = append(mounts, corev1.VolumeMount{Name: "files", MountPath: ansible.FilesDir, ReadOnly: true})
	}
	id := ptrTo(int64(ansible.UID))
	return &batchv1.Job{
		ObjectMeta: m,
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptrTo(int32(2)),
			ActiveDeadlineSeconds:   ptrTo(int64(timeout.Seconds())),
			TTLSecondsAfterFinished: ptrTo(int32(24 * 60 * 60)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: m.Labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptrTo(false),
					EnableServiceLinks:           ptrTo(false),
					Affinity:                     avoidNodes(run.Hosts),
					NodeSelector:                 r.Scheduling.NodeSelector,
					Tolerations:                  r.Scheduling.Tolerations,
					ImagePullSecrets:             r.JobPod.ImagePullSecrets,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: ptrTo(true), RunAsUser: id, RunAsGroup: id, FSGroup: id,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:            "ansible",
						Image:           r.imageOf(hc),
						ImagePullPolicy: r.JobPod.ImagePullPolicy,
						Resources:       r.JobPod.Resources,
						Command:         []string{"/bin/sh", ansible.RunDir + "/run.sh"},
						Env: []corev1.EnvVar{
							{Name: "HOME", Value: "/tmp"},
							{Name: "ANSIBLE_CONFIG", Value: ansible.RunDir + "/ansible.cfg"},
						},
						VolumeMounts: mounts,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptrTo(false),
							ReadOnlyRootFilesystem:   ptrTo(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
					Volumes: volumes,
				},
			},
		},
	}
}

// avoidNodes prefers nodes other than the named ones: a playbook may restart the
// container runtime of the hosts it configures. It is only a preference, so that a
// cluster made of nothing but these hosts still works.
func avoidNodes(names []string) *corev1.Affinity {
	var fields []corev1.NodeSelectorRequirement
	for _, name := range names {
		fields = append(fields, corev1.NodeSelectorRequirement{
			Key: metav1.ObjectNameField, Operator: corev1.NodeSelectorOpNotIn, Values: []string{name},
		})
	}
	return &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		PreferredDuringSchedulingIgnoredDuringExecution: []corev1.PreferredSchedulingTerm{{
			Weight: 100, Preference: corev1.NodeSelectorTerm{MatchFields: fields},
		}},
	}}
}

// runJob returns a run's Job, nil when there is none. A Job of an earlier
// HostConfig of the same name says nothing about this one: it's deleted, and the run waits
// until it and its pods are gone.
func (r *HostConfigReconciler) runJob(ctx context.Context, hc *v1alpha1.HostConfig, run v1alpha1.HostConfigRun) (*batchv1.Job, error) {
	var job batchv1.Job
	name := run.JobName
	if err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: name}, &job); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if metav1.IsControlledBy(&job, hc) {
		return &job, nil
	}
	if job.DeletionTimestamp.IsZero() {
		err := r.Delete(ctx, &job, client.PropagationPolicy(metav1.DeletePropagationForeground), client.Preconditions{UID: &job.UID})
		if client.IgnoreNotFound(err) != nil {
			return nil, fmt.Errorf("deleting Job %s of an earlier HostConfig: %w", name, err)
		}
	}
	return nil, problemf(v1alpha1.ReasonRunning, "waiting until Job %s of an earlier HostConfig with this name is deleted", name)
}

// followRuns looks at the Jobs of all runs. It returns the runs without one. A run that can't be
// looked at doesn't keep the others from being recorded.
func (r *HostConfigReconciler) followRuns(ctx context.Context, hc *v1alpha1.HostConfig) (lost []v1alpha1.HostConfigRun, first error) {
	for _, run := range runsOf(hc) {
		exists, err := r.follow(ctx, hc, run)
		if err != nil {
			first = cmp.Or(first, err)
		} else if !exists {
			lost = append(lost, run)
		}
	}
	return lost, first
}

// follow looks at a run's Job and records its result once it has finished.
// It reports whether the Job exists.
func (r *HostConfigReconciler) follow(ctx context.Context, hc *v1alpha1.HostConfig, run v1alpha1.HostConfigRun) (bool, error) {
	job, err := r.runJob(ctx, hc, run)
	if err != nil || job == nil {
		return false, err
	}
	finished, reason := jobFinished(job)
	if !finished {
		return true, nil
	}
	results, err := r.results(ctx, job)
	if err != nil {
		return true, err
	}
	now := metav1.NewTime(r.now())
	ctx = withJob(ctx, run)
	var failed []string
	for i := range hc.Status.Hosts {
		h := &hc.Status.Hosts[i]
		if h.State != v1alpha1.HostRunning || !slices.Contains(run.Hosts, h.Name) {
			continue
		}
		h.LastRunTime, h.ConfigHash, h.Message = &now, run.ConfigHash, ""
		res := results[h.Name]
		hostRuns.WithLabelValues(hc.Name, cmp.Or(res.Result, "none")).Inc()
		if res.Result == ansible.ResultOK {
			h.State = v1alpha1.HostConfigured
			continue
		}
		h.State = v1alpha1.HostFailed
		switch res.Result {
		case ansible.ResultUnreachable:
			h.Message = "couldn't connect over SSH"
		case ansible.ResultFailed:
			h.Message = "a task failed"
			if res.WrongHostKey() {
				h.Message = "refused: its SSH host key isn't a known one, so another machine may have its address, or its keys were replaced"
			} else if res.Task != "" {
				h.Message = fmt.Sprintf("the task %q failed", res.Task)
			}
		default:
			h.Message = fmt.Sprintf("the run ended without a result (%s)", reason)
		}
		h.Message += fmt.Sprintf("; see: kubectl -n %s logs job/%s", r.Namespace, run.JobName)
		failed = append(failed, h.Name)
		ctrl.LoggerFrom(ctx).Info("host failed: "+h.Message, "host", h.Name, "address", h.Address)
	}
	if len(failed) > 0 {
		r.event(ctx, hc, warning, "RunFailed", "Job %s failed on %s", run.JobName, list(failed, ", "))
	} else {
		r.event(ctx, hc, normal, "RunSucceeded", "Job %s configured %s", run.JobName, list(run.Hosts, ", "))
	}
	return true, r.endRun(ctx, hc, run)
}

// endRun deletes the run's Secrets; the Job and its logs stay for a day.
func (r *HostConfigReconciler) endRun(ctx context.Context, hc *v1alpha1.HostConfig, run v1alpha1.HostConfigRun) error {
	stale := []types.NamespacedName{{Namespace: r.Namespace, Name: run.JobName}}
	if run.BootstrapTokenID != "" {
		stale = append(stale, types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: tokenSecretName(run.BootstrapTokenID)})
	}
	for _, key := range stale {
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}
		if err := r.Delete(ctx, s); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("deleting Secret %s: %w", key, err)
		}
	}
	setRuns(hc, slices.DeleteFunc(runsOf(hc), func(s v1alpha1.HostConfigRun) bool { return s.JobName == run.JobName }))
	return nil
}

func jobFinished(job *batchv1.Job) (bool, string) {
	for _, c := range job.Status.Conditions {
		if c.Status == corev1.ConditionTrue && (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) {
			return true, c.Reason
		}
	}
	return false, ""
}

// results reads each host's result from the Job's last pod that left one.
func (r *HostConfigReconciler) results(ctx context.Context, job *batchv1.Job) (map[string]ansible.HostResult, error) {
	var pods corev1.PodList
	if err := r.Reader.List(ctx, &pods, client.InNamespace(r.Namespace), client.MatchingLabels{batchv1.JobNameLabel: job.Name}); err != nil {
		return nil, fmt.Errorf("listing the pods of Job %s: %w", job.Name, err)
	}
	slices.SortFunc(pods.Items, func(a, b corev1.Pod) int { return b.CreationTimestamp.Compare(a.CreationTimestamp.Time) })
	for _, pod := range pods.Items {
		for _, c := range pod.Status.ContainerStatuses {
			if t := c.State.Terminated; t != nil && t.Message != "" {
				return ansible.ParseResults(t.Message), nil
			}
		}
	}
	return nil, nil
}

// summarize returns the Ready condition and when to look again.
func (r *HostConfigReconciler) summarize(ctx context.Context, hc *v1alpha1.HostConfig) (time.Duration, metav1.Condition, error) {
	var failed, nodes, closed, pending, keyless []string
	waits, wait := 0, ""
	for i := range hc.Status.Hosts {
		h := &hc.Status.Hosts[i]
		h.NodeReady = nil
		if joinsCluster(hc) && h.State == v1alpha1.HostConfigured {
			ready, err := r.nodeReady(ctx, h.Name)
			if err != nil {
				return 0, metav1.Condition{}, err
			}
			h.NodeReady = &ready
			if !ready {
				nodes = append(nodes, h.Name)
			}
		}
		switch h.State {
		case v1alpha1.HostConfigured:
			if h.DrainStartedAt != nil {
				closed = append(closed, h.Name)
			}
		case v1alpha1.HostFailed:
			failed = append(failed, h.Name+": "+h.Message)
		case v1alpha1.HostPending:
			pending = append(pending, h.Name)
			if waitsForTurn(*h) {
				waits, wait = waits+1, strings.TrimPrefix(h.Message, waitingForTurn)
			}
			if h.Message == waitingForKeys {
				keyless = append(keyless, h.Name)
			}
		}
	}
	runs := runsOf(hc)
	switch {
	case len(runs) > 0:
		// The Jobs are watched; this only covers a missed event.
		again := time.Minute
		var texts []string
		for _, run := range runs {
			waiting, err := r.waiting(ctx, run.JobName)
			if err != nil {
				return 0, metav1.Condition{}, err
			}
			if waiting != "" {
				again = podRequeue
				texts = append(texts, fmt.Sprintf("Job %s hasn't started yet: %s", run.JobName, waiting))
				continue
			}
			texts = append(texts, fmt.Sprintf("Job %s is configuring %s", run.JobName, list(run.Hosts, ", ")))
		}
		return again, notReady(v1alpha1.ReasonRunning, "%s", strings.Join(texts, "; ")), nil
	case len(failed) > 0:
		message := list(failed, "; ")
		if waits > 0 {
			message += fmt.Sprintf("; until that works, %d host(s) keep their earlier configuration", waits)
		}
		return min(hostRetry, r.ResyncPeriod), notReady(v1alpha1.ReasonHostFailed, "%s", message), nil
	case len(hc.Status.Hosts) == 0:
		return r.ResyncPeriod, notReady(v1alpha1.ReasonWaitingForHosts, "the VMNodePool has no Ready VMs yet"), nil
	case len(pending) > 0 && isPaused(hc):
		return r.ResyncPeriod, notReady(v1alpha1.ReasonWaitingForHosts, "not configured yet: %s", list(pending, ", ")), nil
	case waits > 0:
		return min(nodeRequeue, r.ResyncPeriod), notReady(v1alpha1.ReasonRollingOut, "%d of %d host(s) wait to get the current configuration%s", waits, len(hc.Status.Hosts), wait), nil
	case len(keyless) > 0:
		return r.ResyncPeriod, notReady(v1alpha1.ReasonWaitingForHosts, "waiting for the SSH host keys of these VMs: %s", list(keyless, ", ")), nil
	case len(pending) > 0:
		return r.ResyncPeriod, notReady(v1alpha1.ReasonWaitingForHosts, "waiting for these VMs to be Ready: %s", list(pending, ", ")), nil
	case len(nodes) > 0:
		return nodeRequeue, notReady(v1alpha1.ReasonNodesNotReady, "joined, but these nodes aren't Ready: %s", list(nodes, ", ")), nil
	case len(closed) > 0:
		return nodeRequeue, notReady(v1alpha1.ReasonRollingOut, "configured; pods can go to these nodes again when they have been back for a minute: %s", list(closed, ", ")), nil
	}
	return r.ResyncPeriod, metav1.Condition{
		Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonReady,
		Message: fmt.Sprintf("%d host(s) configured", len(hc.Status.Hosts)),
	}, nil
}

// waiting says why the newest pod of a Job isn't running yet, or "" when it is.
func (r *HostConfigReconciler) waiting(ctx context.Context, job string) (string, error) {
	var pods corev1.PodList
	if err := r.Reader.List(ctx, &pods, client.InNamespace(r.Namespace), client.MatchingLabels{batchv1.JobNameLabel: job}); err != nil {
		return "", fmt.Errorf("listing the pods of Job %s: %w", job, err)
	}
	if len(pods.Items) == 0 {
		return "it has no pod yet", nil
	}
	pod := slices.MaxFunc(pods.Items, func(a, b corev1.Pod) int { return a.CreationTimestamp.Compare(b.CreationTimestamp.Time) })
	if pod.Status.Phase != corev1.PodPending {
		return "", nil
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return fmt.Sprintf("pod %s can't be scheduled: %s", pod.Name, c.Message), nil
		}
	}
	for _, c := range pod.Status.ContainerStatuses {
		if w := c.State.Waiting; w != nil {
			return strings.TrimSuffix(fmt.Sprintf("pod %s on node %s is waiting: %s: %s", pod.Name, pod.Spec.NodeName, w.Reason, w.Message), ": "), nil
		}
	}
	return fmt.Sprintf("pod %s is pending", pod.Name), nil
}

func (r *HostConfigReconciler) nodeReady(ctx context.Context, name string) (bool, error) {
	var node corev1.Node
	if err := r.Reader.Get(ctx, types.NamespacedName{Name: name}, &node); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return isNodeReady(&node), nil
}

func (r *HostConfigReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// event records an event of a run on the HostConfig, and logs it.
func (r *HostConfigReconciler) event(ctx context.Context, hc *v1alpha1.HostConfig, eventType, reason, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	ctrl.LoggerFrom(ctx).Info(text, "reason", reason)
	record(r.Recorder, hc, eventType, reason, text)
}

// withJob names the run's Job in what is logged.
func withJob(ctx context.Context, run v1alpha1.HostConfigRun) context.Context {
	return ctrl.LoggerInto(ctx, ctrl.LoggerFrom(ctx).WithValues("job", run.JobName))
}

// forNodePool maps a VMNodePool to the HostConfigs that configure its VMs.
func (r *HostConfigReconciler) forNodePool(ctx context.Context, obj client.Object) []reconcile.Request {
	var list v1alpha1.HostConfigList
	if err := r.List(ctx, &list); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "listing HostConfigs", "vmNodePool", obj.GetName())
		return nil
	}
	var reqs []reconcile.Request
	for _, hc := range list.Items {
		if ref := hc.Spec.VMNodePoolRef; ref != nil && ref.Name == obj.GetName() {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: hc.Name}})
		}
	}
	return reqs
}

// SetupWithManager registers the reconciler.
func (r *HostConfigReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// HostConfigs may have been deleted while no operator ran.
	if err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if err := r.reopenOrphans(ctx); err != nil && ctx.Err() == nil {
			ctrl.LoggerFrom(ctx).Info("couldn't look for nodes that are still cordoned for a deleted HostConfig", "error", err.Error())
		}
		return nil
	})); err != nil {
		return err
	}
	return ctrl.NewControllerManagedBy(mgr).
		// The annotations ask for another run, or for none.
		For(&v1alpha1.HostConfig{}, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{},
		))).
		Owns(&batchv1.Job{}).
		Watches(&v1alpha1.VMNodePool{}, handler.EnqueueRequestsFromMapFunc(r.forNodePool)).
		Named("hostconfig").
		WithOptions(options()).Complete(quietShutdown(r))
}
