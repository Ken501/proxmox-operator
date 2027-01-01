package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	schedulinghelper "k8s.io/component-helpers/scheduling/corev1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// DefaultDrainTimeout is the default of DrainTimeout.
const DefaultDrainTimeout = 10 * time.Minute

// evictWait is how long the operator waits for the answer to one eviction.
const evictWait = 5 * time.Second

// kubeNode returns the Kubernetes node of a VM, nil when it has none. The label keeps the
// operator away from other nodes that happen to have the VM's name.
func (p *pass) kubeNode(ctx context.Context, name string) (*corev1.Node, error) {
	var node corev1.Node
	if err := p.Reader.Get(ctx, types.NamespacedName{Name: name}, &node); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if node.Labels[nodePoolLabel] != p.nodePool.Name {
		return nil, nil
	}
	return &node, nil
}

// drain moves the pods off a VM's Kubernetes node. It reports whether the VM can be
// powered off: when no pod is left, the kubelet can't stop them anymore, or DrainTimeout
// has passed.
func (p *pass) drain(ctx context.Context, e *v1alpha1.VMStatus) bool {
	if p.DrainTimeout <= 0 {
		return true
	}
	if e.DrainStartedAt != nil && p.now().Sub(e.DrainStartedAt.Time) > p.DrainTimeout {
		vmLog(ctx, e).Info("draining took too long; powering the VM off with pods left on its node", "drainTimeout", p.DrainTimeout.String())
		return true
	}
	node, err := p.kubeNode(ctx, e.Name)
	if err == nil && (node == nil || !isNodeReady(node)) {
		return true
	}
	if e.DrainStartedAt == nil {
		e.DrainStartedAt = &metav1.Time{Time: p.now()}
		p.event(ctx, e, normal, "Draining", "draining Kubernetes node %s", e.Name)
	}
	var left int
	var blocked []string
	if err == nil {
		since := e.DrainStartedAt.Time
		if began, ok := replacingSince(node); ok && began.Before(since) {
			since = began // its pods have been leaving since then
		}
		left, blocked, err = p.evictPods(ctx, node, since)
	}
	switch {
	case err != nil:
		e.Message = fmt.Sprintf("draining the Kubernetes node: %v", err)
		p.errs = append(p.errs, fmt.Errorf("VM %s: %s", e.Name, e.Message))
	case left == 0:
		return true
	case len(blocked) > 0:
		e.Message = fmt.Sprintf("draining the Kubernetes node: %d pods left; a PodDisruptionBudget holds %s", left, list(blocked, ", "))
	default:
		e.Message = fmt.Sprintf("draining the Kubernetes node: %d pods left", left)
	}
	return false
}

// deletingAnnotation is since when a node has been cordoned because its VM is being deleted.
const deletingAnnotation = "pvekit.dev/deleting-since"

// evictPods cordons a node and evicts its pods. It returns how many are still there, and
// those a PodDisruptionBudget protects. Pods that came back since then aren't evicted and don't count.
func (p *pass) evictPods(ctx context.Context, node *corev1.Node, since time.Time) (left int, blocked []string, err error) {
	// A HostConfig that cordoned it must not uncordon it anymore.
	if _, other := node.Annotations[drainedForAnnotation]; other || !node.Spec.Unschedulable {
		base := node.DeepCopy()
		node.Spec.Unschedulable = true
		delete(node.Annotations, drainedForAnnotation)
		metav1.SetMetaDataAnnotation(&node.ObjectMeta, deletingAnnotation, p.now().UTC().Format(time.RFC3339))
		if err := p.Patch(ctx, node, client.MergeFrom(base)); err != nil {
			return 0, nil, err
		}
	}
	return evictFrom(ctx, p.Client, p.Reader, node, func(pod *corev1.Pod) bool { return cameBack(pod, since) })
}

// reopenFound lets pods on the nodes of VMs again that this operator found in Proxmox, if it had
// cordoned them. Why it had is lost with the node pool's status, for example when a backup was restored.
func (p *pass) reopenFound(ctx context.Context) {
	for i := range p.nodePool.Status.VMs {
		e := &p.nodePool.Status.VMs[i]
		p.mu.Lock()
		found := p.found[e.Name]
		p.mu.Unlock()
		if !found {
			continue
		}
		if e.Phase != v1alpha1.VMPhaseDeleting {
			if err := p.reopen(ctx, e); err != nil {
				vmLog(ctx, e).Info("couldn't uncordon node "+e.Name+"; trying again", "error", err.Error())
				p.recheckIn(removingPause)
				continue
			}
		}
		p.mu.Lock()
		delete(p.found, e.Name)
		p.mu.Unlock()
	}
}

func (p *pass) reopen(ctx context.Context, e *v1alpha1.VMStatus) error {
	node, err := p.kubeNode(ctx, e.Name)
	if err != nil || node == nil {
		return err
	}
	base := node.DeepCopy()
	for _, mark := range []string{deletingAnnotation, removingAnnotation, replacingAnnotation} {
		if node.Annotations[mark] != "" {
			_, node.Spec.Unschedulable = node.Annotations[cordonedAnnotation]
			delete(node.Annotations, mark)
		}
	}
	if len(node.Annotations) == len(base.Annotations) {
		return nil
	}
	delete(node.Annotations, cordonedAnnotation)
	if err := p.Patch(ctx, node, client.MergeFrom(base)); err != nil {
		return client.IgnoreNotFound(err)
	}
	vmLog(ctx, e).Info("uncordoned node " + node.Name + ": the node pool's status doesn't say any more why its VM was to go")
	return nil
}

// evictFrom evicts the pods on a node, except those that stay. A pod that can't be evicted, for
// example because it has two PodDisruptionBudgets, doesn't keep the others: err is then about the
// first of them, and left counts them too.
func evictFrom(ctx context.Context, c client.Client, reader client.Reader, node *corev1.Node, stays func(*corev1.Pod) bool) (left int, blocked []string, err error) {
	var pods corev1.PodList
	if err := reader.List(ctx, &pods, client.MatchingFields{"spec.nodeName": node.Name}); err != nil {
		return 0, nil, err
	}
	var ask []*corev1.Pod
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !movable(pod) || stays(pod) {
			continue
		}
		left++
		if pod.DeletionTimestamp == nil {
			ask = append(ask, pod)
		}
	}
	held, errs := make([]bool, len(ask)), make([]error, len(ask))
	inParallel(len(ask), func(i int) { held[i], errs[i] = evict(ctx, c, ask[i]) })
	failed := 0
	for i, pod := range ask {
		switch {
		case apierrors.IsNotFound(errs[i]):
			left--
		case held[i]:
			blocked = append(blocked, pod.Namespace+"/"+pod.Name)
		case errs[i] != nil:
			if failed++; failed == 1 {
				err = fmt.Errorf("evicting pod %s/%s: %w", pod.Namespace, pod.Name, errs[i])
			}
		}
	}
	if failed > 1 {
		err = fmt.Errorf("%w (and %d more pods)", err, failed-1)
	}
	return left, blocked, err
}

// ignoresCordon reports whether the scheduler may put a pod on a node that is cordoned.
func ignoresCordon(pod *corev1.Pod) bool {
	cordon := []corev1.Taint{{Key: corev1.TaintNodeUnschedulable, Effect: corev1.TaintEffectNoSchedule}}
	_, keepsOff := schedulinghelper.FindMatchingUntoleratedTaint(logr.Discard(), cordon, pod.Spec.Tolerations, nil, false)
	return !keepsOff
}

// cameBack reports whether the scheduler put a pod on a node again that has been cordoned since
// then. To evict it would only start it there once more, so it is left alone, as a DaemonSet's.
func cameBack(pod *corev1.Pod, since time.Time) bool {
	return ignoresCordon(pod) && pod.CreationTimestamp.After(since)
}

// evict asks the API server to evict a pod. held is true when a PodDisruptionBudget doesn't
// allow it now.
func evict(ctx context.Context, c client.Client, pod *corev1.Pod, opts ...client.SubResourceCreateOption) (held bool, err error) {
	// While the budget is new, the API server says to come back in 10 seconds, and the client
	// would do so ten times before it returns.
	limited, cancel := context.WithTimeout(ctx, evictWait)
	defer cancel()
	err = c.SubResource("eviction").Create(limited, pod, &policyv1.Eviction{}, opts...)
	if apierrors.IsTooManyRequests(err) || err != nil && limited.Err() != nil && ctx.Err() == nil {
		return true, nil
	}
	return false, err
}

// movable reports whether a pod must leave its node before the node goes: not a DaemonSet's or
// a static pod, and not one that has ended.
func movable(pod *corev1.Pod) bool {
	owner := metav1.GetControllerOf(pod)
	_, static := pod.Annotations[corev1.MirrorPodAnnotationKey]
	return !static && (owner == nil || owner.Kind != "DaemonSet") && pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
}

// protected returns which of the VMs have DoNotDisruptAnnotation on their Kubernetes node or
// on a pod that would have to leave it.
func (p *pass) protected(ctx context.Context, vms []v1alpha1.VMStatus) (map[string]bool, error) {
	found := map[string]bool{}
	if p.DrainTimeout <= 0 {
		return found, nil // the operator has nothing to do with the nodes
	}
	var mu sync.Mutex
	var errs []error
	inParallel(len(vms), func(i int) {
		yes, err := p.isProtected(ctx, vms[i].Name)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, err)
		}
		found[vms[i].Name] = yes
	})
	return found, errors.Join(errs...)
}

func (p *pass) isProtected(ctx context.Context, name string) (bool, error) {
	node, err := p.kubeNode(ctx, name)
	if err != nil || node == nil {
		return false, err
	}
	if isSet(node, v1alpha1.DoNotDisruptAnnotation) {
		return true, nil
	}
	var pods corev1.PodList
	if err := p.Reader.List(ctx, &pods, client.MatchingFields{"spec.nodeName": name}); err != nil {
		return false, err
	}
	return slices.ContainsFunc(pods.Items, func(pod corev1.Pod) bool {
		return movable(&pod) && isSet(&pod, v1alpha1.DoNotDisruptAnnotation)
	}), nil
}

// deleteNode deletes the Kubernetes node of a VM that is gone.
func (p *pass) deleteNode(ctx context.Context, e *v1alpha1.VMStatus) error {
	if p.DrainTimeout <= 0 {
		return nil
	}
	node, err := p.kubeNode(ctx, e.Name)
	if err == nil && node == nil {
		return nil
	}
	if err == nil {
		err = client.IgnoreNotFound(p.Delete(ctx, node, client.Preconditions{UID: &node.UID}))
	}
	if apierrors.IsForbidden(err) {
		p.event(ctx, e, warning, "NodeNotDeleted", "couldn't delete Kubernetes node %s; delete it by hand: %v", e.Name, err)
		return nil // trying again wouldn't help
	}
	if err != nil {
		return fmt.Errorf("deleting its Kubernetes node: %w", err)
	}
	p.event(ctx, e, normal, "NodeDeleted", "deleted Kubernetes node %s", e.Name)
	return nil
}

func isNodeReady(node *corev1.Node) bool {
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}
