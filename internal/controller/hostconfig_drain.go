package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/ansible"
)

// Moving the pods off a node before its host gets a changed configuration (spec.rollout.drain).

// drainedForAnnotation on a node names the HostConfig that it was cordoned for, with its UID.
// It tells that cordon from everybody else's: only a node that has it is uncordoned after the
// run. When the node's VM is to be deleted meanwhile, the node pool takes the cordon over.
const drainedForAnnotation = "pvekit.dev/drained-for"

func drainsHosts(hc *v1alpha1.HostConfig) bool {
	return hc.Spec.Rollout != nil && hc.Spec.Rollout.Drain && joinsCluster(hc)
}

func drainMark(hc *v1alpha1.HostConfig) string { return hc.Name + "/" + string(hc.UID) }

// node returns a host's Kubernetes node, nil when it has none.
func (r *HostConfigReconciler) node(ctx context.Context, name string) (*corev1.Node, error) {
	var node corev1.Node
	if err := r.Reader.Get(ctx, types.NamespacedName{Name: name}, &node); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return &node, nil
}

// keepsPods returns why a host's node can't be drained now, "" when it can.
func (r *HostConfigReconciler) keepsPods(ctx context.Context, name string) (string, error) {
	node, err := r.node(ctx, name)
	if err != nil || node == nil {
		return "", err
	}
	if node.Annotations[removingAnnotation] != "" || node.Annotations[replacingAnnotation] != "" {
		return "its VM is about to be removed", nil
	}
	if isSet(node, v1alpha1.DoNotDisruptAnnotation) {
		return "its node has the annotation " + v1alpha1.DoNotDisruptAnnotation, nil
	}
	var pods corev1.PodList
	if err := r.Reader.List(ctx, &pods, client.MatchingFields{"spec.nodeName": name}); err != nil {
		return "", err
	}
	for i := range pods.Items {
		if pod := &pods.Items[i]; movable(pod) && isSet(pod, v1alpha1.DoNotDisruptAnnotation) {
			return fmt.Sprintf("pod %s/%s has the annotation %s", pod.Namespace, pod.Name, v1alpha1.DoNotDisruptAnnotation), nil
		}
	}
	return "", nil
}

// drainHosts moves the pods off the nodes of these hosts. It returns what it still waits for,
// "" when the run can start.
func (r *HostConfigReconciler) drainHosts(ctx context.Context, hc *v1alpha1.HostConfig, names []string) (string, error) {
	nodes := map[string]*corev1.Node{}
	started := false
	for i := range hc.Status.Hosts {
		h := &hc.Status.Hosts[i]
		if !slices.Contains(names, h.Name) {
			continue
		}
		node, err := r.node(ctx, h.Name)
		if err != nil {
			return "", err
		}
		if node == nil || !isNodeReady(node) {
			continue // its kubelet couldn't stop the pods
		}
		nodes[h.Name] = node
		if h.DrainStartedAt == nil {
			h.DrainStartedAt = &metav1.Time{Time: r.now()}
			r.event(ctx, hc, normal, "Draining", "draining Kubernetes node %s before its configuration changes", h.Name)
			started = true
		}
	}
	if started {
		// Recorded first: otherwise nobody would uncordon the nodes after a crash.
		if err := r.Status().Update(ctx, hc); err != nil {
			return "", err
		}
	}
	var waits []string
	for _, h := range hc.Status.Hosts {
		node := nodes[h.Name]
		if node == nil {
			continue
		}
		left, blocked, err := 0, []string(nil), r.cordonFor(ctx, hc, node)
		if err == nil {
			left, blocked, err = evictFrom(ctx, r.Client, r.Reader, node, func(pod *corev1.Pod) bool {
				return r.isSelf(pod) || cameBack(pod, h.DrainStartedAt.Time)
			})
		}
		late := r.now().Sub(h.DrainStartedAt.Time) > r.DrainTimeout
		switch {
		case err != nil && (left == 0 || !late):
			// Not even a timeout starts a run on a node that couldn't be cordoned, or whose pods aren't known.
			waits = append(waits, fmt.Sprintf("draining node %s: %v", h.Name, err))
		case left == 0:
		case late:
			ctrl.LoggerFrom(ctx).Info("draining took too long; configuring the host with pods left on its node", "host", h.Name, "podsLeft", left, "drainTimeout", r.DrainTimeout.String())
		case len(blocked) > 0:
			waits = append(waits, fmt.Sprintf("draining node %s: %d pods left; a PodDisruptionBudget holds %s", h.Name, left, list(blocked, ", ")))
		default:
			waits = append(waits, fmt.Sprintf("draining node %s: %d pods left", h.Name, left))
		}
	}
	return strings.Join(waits, "; "), nil
}

// isSelf reports whether a pod is this operator's: it would have to find another node before
// it could go on, and in a small cluster there may be none.
func (r *HostConfigReconciler) isSelf(pod *corev1.Pod) bool {
	return pod.Namespace == r.Namespace && pod.Name == r.PodName
}

// cordonFor cordons a node for a HostConfig. One that is cordoned already stays as it is, also
// after the run.
func (r *HostConfigReconciler) cordonFor(ctx context.Context, hc *v1alpha1.HostConfig, node *corev1.Node) error {
	if node.Spec.Unschedulable {
		return nil
	}
	base := node.DeepCopy()
	node.Spec.Unschedulable = true
	metav1.SetMetaDataAnnotation(&node.ObjectMeta, drainedForAnnotation, drainMark(hc))
	return r.Patch(ctx, node, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// uncordon lets pods on a node again that was cordoned for a HostConfig.
func (r *HostConfigReconciler) uncordon(ctx context.Context, node *corev1.Node) error {
	base := node.DeepCopy()
	node.Spec.Unschedulable = false
	delete(node.Annotations, drainedForAnnotation)
	if err := r.Patch(ctx, node, client.MergeFrom(base)); err != nil {
		return client.IgnoreNotFound(err)
	}
	ctrl.LoggerFrom(ctx).Info("pods can go to node " + node.Name + " again")
	return nil
}

// reopen does that for a host, if its node was cordoned for hc.
func (r *HostConfigReconciler) reopen(ctx context.Context, hc *v1alpha1.HostConfig, h *v1alpha1.HostStatus) error {
	node, err := r.node(ctx, h.Name)
	if err == nil && node != nil && node.Annotations[drainedForAnnotation] == drainMark(hc) {
		err = r.uncordon(ctx, node)
	}
	if err != nil {
		return fmt.Errorf("uncordoning node %s: %w", h.Name, err)
	}
	h.DrainStartedAt = nil
	return nil
}

// reopenGone reopens the nodes of hosts that hc doesn't have anymore.
func (r *HostConfigReconciler) reopenGone(ctx context.Context, hc *v1alpha1.HostConfig, in *inputs) error {
	for i := range hc.Status.Hosts {
		h := &hc.Status.Hosts[i]
		if h.DrainStartedAt != nil && !slices.ContainsFunc(in.hosts, func(o ansible.Host) bool { return o.Name == h.Name }) {
			if err := r.reopen(ctx, hc, h); err != nil {
				return err
			}
		}
	}
	return nil
}

// reopenDone reopens the nodes whose hosts are configured, or don't need to be drained anymore.
// A host whose run failed keeps its node cordoned until one succeeds.
func (r *HostConfigReconciler) reopenDone(ctx context.Context, hc *v1alpha1.HostConfig) error {
	for i := range hc.Status.Hosts {
		h := &hc.Status.Hosts[i]
		if h.DrainStartedAt == nil {
			continue
		}
		switch {
		case h.State == v1alpha1.HostConfigured && h.LastRunTime != nil && !h.LastRunTime.Before(h.DrainStartedAt):
			node, err := r.node(ctx, h.Name)
			if err != nil {
				return err
			}
			if node != nil && (!isNodeReady(node) || r.now().Sub(h.LastRunTime.Time) < rolloutSettle) {
				continue
			}
		case h.State == v1alpha1.HostConfigured: // the change was taken back
		case h.State == v1alpha1.HostPending && h.ConfigHash != "" && !drainsHosts(hc):
		default:
			continue
		}
		if err := r.reopen(ctx, hc, h); err != nil {
			return err
		}
	}
	return nil
}

// reopenOrphans reopens the nodes that were cordoned for HostConfigs that don't exist anymore.
func (r *HostConfigReconciler) reopenOrphans(ctx context.Context) error {
	if r.DrainTimeout <= 0 {
		return nil
	}
	var nodes corev1.NodeList
	if err := r.Reader.List(ctx, &nodes); err != nil {
		return err
	}
	for i := range nodes.Items {
		node := &nodes.Items[i]
		mark := node.Annotations[drainedForAnnotation]
		if mark == "" {
			continue
		}
		name, _, _ := strings.Cut(mark, "/")
		var hc v1alpha1.HostConfig
		err := r.Get(ctx, types.NamespacedName{Name: name}, &hc)
		if err == nil && drainMark(&hc) == mark && hc.DeletionTimestamp.IsZero() {
			continue
		}
		if err == nil || apierrors.IsNotFound(err) {
			err = r.uncordon(ctx, node)
		}
		if err != nil {
			return fmt.Errorf("uncordoning node %s: %w", node.Name, err)
		}
	}
	return nil
}
