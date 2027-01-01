package controller

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/fit"
)

// Emptying nodes whose pods all have room on other nodes. The VM stays as it is meanwhile: its
// node is cordoned and its pods are evicted, and once it is empty, removeEmpty deletes it. Until
// then, uncordoning it is all it takes to stop.

// startingPod is how old a pod can be and still count as just starting. While there is one,
// no other node is emptied.
const startingPod = 10 * time.Minute

func removesUnderused(np *v1alpha1.VMNodePool) bool {
	return np.Spec.Disruption.ConsolidationPolicy == v1alpha1.WhenEmptyOrUnderutilized
}

// isMoving reports whether the operator is emptying a VM's node.
func isMoving(e *v1alpha1.VMStatus, node *corev1.Node) bool {
	if e.UnderusedSince == nil || node == nil {
		return false
	}
	_, ours := removingSince(node)
	return ours
}

// busyNode is a node of the node pool that runs pods.
type busyNode struct {
	vm   *v1alpha1.VMStatus
	node *corev1.Node
	pods []*corev1.Pod // that would have to move
}

// emptyUnderused empties at most one of the nodes. may is how many the replicas and budgets
// allow. It returns when to look again at the latest, and what there is to say about the nodes.
func (p *pass) emptyUnderused(ctx context.Context, busy []busyNode, after time.Duration, may int) (next time.Duration, notes []string) {
	next = emptyPause
	if len(busy) == 0 {
		return next, nil
	}
	note := func(b busyNode, format string, args ...any) {
		notes = append(notes, "node "+b.node.Name+" "+fmt.Sprintf(format, args...))
	}
	log := ctrl.LoggerFrom(ctx)
	var nodes corev1.NodeList
	var pods corev1.PodList
	err := p.Reader.List(ctx, &nodes)
	if err == nil {
		err = p.Reader.List(ctx, &pods)
	}
	if err != nil {
		log.Info("couldn't look for underused nodes; trying again", "error", err.Error())
		return next, nil
	}
	on, starting := map[string][]corev1.Pod{}, false
	for i := range pods.Items {
		pod := &pods.Items[i]
		on[pod.Spec.NodeName] = append(on[pod.Spec.NodeName], *pod)
		starting = starting || pod.Status.Phase == corev1.PodPending && p.now().Sub(pod.CreationTimestamp.Time) < startingPod
	}
	var targets []fit.Target
	var marked []string // nodes of all pools that are being emptied or removed
	for i := range nodes.Items {
		node := &nodes.Items[i]
		_, removing := removingSince(node)
		if _, replacing := replacingSince(node); removing || replacing {
			marked = append(marked, node.Name)
		}
		_, ofPool := node.Labels[nodePoolLabel]
		// An empty node of a pool goes by itself; pods that move there would keep it.
		if !isNodeReady(node) || node.Spec.Unschedulable || ofPool && !slices.ContainsFunc(on[node.Name], func(pod corev1.Pod) bool { return movable(&pod) }) {
			continue
		}
		targets = append(targets, fit.Target{Free: fit.Free(node, on[node.Name]), Pods: on[node.Name]})
	}

	// The node that is being emptied first, then those with the fewest pods.
	slices.SortStableFunc(busy, func(a, b busyNode) int {
		if x, y := isMoving(a.vm, a.node), isMoving(b.vm, b.node); x != y {
			if x {
				return -1
			}
			return 1
		}
		return cmp.Compare(len(a.pods), len(b.pods))
	})
	started := len(marked) > 0
	volumes := p.volumes(ctx)
	for _, b := range busy {
		moving := isMoving(b.vm, b.node)
		others := slices.DeleteFunc(slices.Clone(targets), func(t fit.Target) bool { return t.Free.Name == b.node.Name })
		if why := p.mustStay(b.pods, others, volumes, after, moving); why != nil {
			if moving {
				p.stopMoving(ctx, b, why.Error())
			}
			b.vm.UnderusedSince = nil
			note(b, "stays: %v", why)
			continue
		}
		if moving {
			since, _ := removingSince(b.node)
			took := p.now().Sub(since)
			switch {
			case may <= 0:
				p.stopMoving(ctx, b, "replicas or disruption.budgets keep it")
			case took > p.DrainTimeout:
				p.stopMoving(ctx, b, "its pods couldn't leave within "+p.DrainTimeout.String())
			case took < removingPause && slices.ContainsFunc(marked, func(name string) bool { return name < b.node.Name }):
				// Two pools began at the same time and may count on the same room.
				p.stopMoving(ctx, b, "another node is being removed")
			case took >= removingPause:
				if _, _, err := p.evictPods(ctx, b.node, since); err != nil {
					log.Info("couldn't move all pods off node "+b.node.Name+"; trying again", "error", err.Error())
				}
				next = min(next, removingPause)
			default:
				next = min(next, removingPause-took)
			}
			continue
		}
		if b.vm.UnderusedSince == nil {
			b.vm.UnderusedSince = &metav1.Time{Time: p.now()}
		}
		if wait := after - p.now().Sub(b.vm.UnderusedSince.Time); wait > 0 {
			next = min(next, wait)
			continue
		}
		switch {
		case may <= 0:
			note(b, "stays: replicas or disruption.budgets keep it")
			continue
		case started || starting: // its turn comes
			continue
		case !p.mayMoveAgain(b.vm.Name):
			note(b, "stays for now: emptying it was tried a short time ago")
			continue
		}
		if err := p.mayEvict(ctx, b.pods); err != nil {
			note(b, "stays: %v", err)
			continue
		}
		if isSet(p.nodePool, v1alpha1.ConsolidationDryRunAnnotation) {
			started = true // the others may need the room that its pods would take
			note(b, "would go: its %d pod(s) have room on other nodes (dry run)", len(b.pods))
			continue
		}
		if err := p.cordonEmpty(ctx, b.node); err != nil {
			log.Info("couldn't cordon the underused node "+b.node.Name+"; trying again", "error", err.Error())
			continue
		}
		started = true
		p.movedNow(b.vm.Name)
		p.event(ctx, b.vm, normal, "Consolidating", "moving %d pod(s) off node %s: they have room on other nodes", len(b.pods), b.node.Name)
		next = min(next, removingPause)
	}
	return next, notes
}

// mustStay returns why a node's pods can't all move, nil when they can.
func (p *pass) mustStay(pods []*corev1.Pod, targets []fit.Target, volumes fit.Volumes, after time.Duration, moving bool) error {
	var move []*corev1.Pod
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil {
			continue // it leaves already
		}
		if isSet(pod, v1alpha1.DoNotDisruptAnnotation) {
			return fmt.Errorf("pod %s/%s has the annotation %s", pod.Namespace, pod.Name, v1alpha1.DoNotDisruptAnnotation)
		}
		if ignoresCordon(pod) {
			return fmt.Errorf("pod %s/%s tolerates cordoned nodes and could come back", pod.Namespace, pod.Name)
		}
		if !moving && p.now().Sub(pod.CreationTimestamp.Time) < after {
			return fmt.Errorf("pod %s/%s is new", pod.Namespace, pod.Name)
		}
		move = append(move, pod)
	}
	return fit.Move(move, targets, volumes, p.nodePool.Spec.Disruption.DeleteEmptyDirData)
}

// mayEvict asks the API server whether each pod could be evicted now, without doing it, and
// returns why not.
func (p *pass) mayEvict(ctx context.Context, pods []*corev1.Pod) error {
	dryRun := &client.SubResourceCreateOptions{CreateOptions: client.CreateOptions{DryRun: []string{metav1.DryRunAll}}}
	for _, pod := range pods {
		held, err := evict(ctx, p.Client, pod.DeepCopy(), dryRun)
		switch {
		case held:
			return fmt.Errorf("a PodDisruptionBudget holds pod %s/%s", pod.Namespace, pod.Name)
		case client.IgnoreNotFound(err) != nil:
			return fmt.Errorf("pod %s/%s can't be evicted: %w", pod.Namespace, pod.Name, err)
		}
	}
	return nil
}

// stopMoving lets pods on a node again. Those that have moved stay where they are.
func (p *pass) stopMoving(ctx context.Context, b busyNode, why string) {
	p.event(ctx, b.vm, normal, "ConsolidationStopped", "node %s stays: %s", b.node.Name, why)
	p.keep(ctx, b.vm, b.node)
}

// mayMoveAgain reports whether enough time has passed since a node was last being emptied. The
// time doubles with each attempt.
func (p *pass) mayMoveAgain(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	t, ok := p.moves[name]
	return !ok || !p.now().Before(t.again())
}

func (p *pass) movedNow(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.moves == nil {
		p.moves = map[string]try{}
	}
	for old, t := range p.moves { // of VMs that are gone
		if p.now().Sub(t.at) > 2*maxTryAgain {
			delete(p.moves, old)
		}
	}
	p.moves[name] = try{times: p.moves[name].times + 1, at: p.now()}
}
