package controller

import (
	"context"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/fit"
)

// Removing nodes that run nothing, the other half of adding VMs for pending pods.

const (
	// removingAnnotation is since when a node has been cordoned because it is empty. It tells
	// the operator's own cordon from somebody else's, which it leaves alone.
	removingAnnotation = "pvekit.dev/removing-since"
	// removingPause is how long a node stays cordoned before its VM is deleted. A pod that the
	// scheduler was just placing shows up in that time.
	removingPause = 10 * time.Second
	// emptyPause is how often the pods on a node pool's nodes are read.
	emptyPause = time.Minute
	// defaultConsolidateAfter is the API's default.
	defaultConsolidateAfter = 5 * time.Minute
)

// emptyCheck is a look for the empty nodes of a node pool.
type emptyCheck struct {
	next time.Time
	held int // empty nodes that stay because of the budgets
	// underused says why nodes with room elsewhere for their pods stay, or would go.
	underused []string
}

// consolidateAfter returns how long a node must be empty before it goes; ok is false for never.
func consolidateAfter(np *v1alpha1.VMNodePool) (after time.Duration, ok bool) {
	switch s := np.Spec.Disruption.ConsolidateAfter; s {
	case "Never":
		return 0, false
	case "":
		return defaultConsolidateAfter, true
	default:
		after, err := time.ParseDuration(s)
		return after, err == nil
	}
}

// recheckIn makes the next check come after d at the latest.
func (p *pass) recheckIn(d time.Duration) {
	d = max(d, time.Second)
	if p.recheck == 0 || d < p.recheck {
		p.recheck = d
	}
}

// removeEmpty marks VMs for deletion whose nodes have run nothing but DaemonSet pods for
// consolidateAfter, and lowers the number of VMs the node pool should have. It never goes
// below its replicas.
func (p *pass) removeEmpty(ctx context.Context) {
	np := p.nodePool
	if np.Status.ExtraVMs > 0 {
		return // the new VM of a replacement is empty at first
	}
	after, on := consolidateAfter(np)
	spare := target(np) - int(ptrValue(np.Spec.Replicas))
	if !on || p.DrainTimeout <= 0 || p.waiting || spare <= 0 {
		p.mu.Lock()
		delete(p.emptyChecks, np.Name)
		p.mu.Unlock()
		p.keepAll(ctx)
		return
	}
	if p.settling { // the node may be just what the pod needs
		p.recheckIn(podSettle)
		return
	}
	if wait := p.untilEmptyCheck(); wait > 0 {
		p.recheckIn(wait)
		return
	}
	next, held := emptyPause, 0
	var underused []string
	defer func() {
		p.mu.Lock()
		p.emptyChecks[np.Name] = emptyCheck{next: p.now().Add(next), held: held, underused: underused}
		p.mu.Unlock()
		p.recheckIn(next)
	}()

	log := ctrl.LoggerFrom(ctx)
	var nodes corev1.NodeList
	if err := p.Reader.List(ctx, &nodes, client.MatchingLabels{nodePoolLabel: np.Name}); err != nil {
		log.Info("couldn't look for empty nodes; trying again", "error", err.Error())
		return
	}
	p.learnOffers(nodes.Items)
	vms := activeVMs(np.Status.VMs)
	slices.SortStableFunc(vms, func(a, b int) int { // newest first
		return createdAt(np.Status.VMs[b], p.now()).Compare(createdAt(np.Status.VMs[a], p.now()))
	})
	found := make([]*corev1.Node, len(vms))
	empty := make([]bool, len(vms))
	errs := make([]error, len(vms))
	busy := make([]busyNode, len(vms))
	inParallel(len(vms), func(i int) {
		at := slices.IndexFunc(nodes.Items, func(n corev1.Node) bool { return n.Name == np.Status.VMs[vms[i]].Name })
		if at < 0 {
			return
		}
		found[i] = &nodes.Items[at]
		if !p.mayGo(found[i]) {
			return
		}
		var pods corev1.PodList
		errs[i] = p.Reader.List(ctx, &pods, client.MatchingFields{"spec.nodeName": found[i].Name})
		busy[i] = busyNode{vm: &np.Status.VMs[vms[i]], node: found[i]}
		for j := range pods.Items {
			if movable(&pods.Items[j]) {
				busy[i].pods = append(busy[i].pods, &pods.Items[j])
			}
		}
		empty[i] = errs[i] == nil && len(busy[i].pods) == 0
	})

	// The nodes that are cordoned already come first, so that the budgets don't change their mind.
	order := make([]int, len(vms))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cordonedFirst(found[a]) - cordonedFirst(found[b]) })
	going := len(np.Status.VMs) - len(vms)
	most := p.mayRemove(v1alpha1.DisruptionEmpty, len(vms)) - going
	mostUnderused := p.mayRemove(v1alpha1.DisruptionUnderutilized, len(vms)) - going
	var used []busyNode
	for _, i := range order {
		e, node := &np.Status.VMs[vms[i]], found[i]
		if errs[i] != nil {
			log.Info("couldn't read the pods on node "+e.Name+"; trying again", "error", errs[i].Error())
			continue
		}
		moved := isMoving(e, node) // its pods have left because the operator evicted them
		if removesUnderused(np) && e.Phase == v1alpha1.VMPhaseReady && len(busy[i].pods) > 0 && (moved || cordonedFirst(node) == 1) {
			e.EmptySince = nil
			used = append(used, busy[i])
			continue
		}
		if e.Phase != v1alpha1.VMPhaseReady || !empty[i] {
			p.keep(ctx, e, node)
			continue
		}
		if e.EmptySince == nil {
			e.EmptySince = &metav1.Time{Time: p.now()}
		}
		if wait := after - p.now().Sub(e.EmptySince.Time); wait > 0 && !moved {
			next = min(next, wait)
			continue
		}
		if spare == 0 {
			p.uncordon(ctx, node)
			continue
		}
		if !moved && most <= 0 || moved && mostUnderused <= 0 {
			held++
			p.uncordon(ctx, node)
			e.UnderusedSince = nil
			continue
		}
		spare--
		most--
		mostUnderused--
		since, cordoned := removingSince(node)
		if !cordoned {
			if err := p.cordonEmpty(ctx, node); err != nil {
				log.Info("couldn't cordon the empty node "+node.Name+"; trying again", "error", err.Error())
				continue
			}
			next = min(next, removingPause)
			continue
		}
		if wait := removingPause - p.now().Sub(since); wait > 0 {
			next = min(next, wait)
			continue
		}
		p.event(ctx, e, normal, "ScalingDown", "deleting VM %s (VMID %d): its node has run nothing since %s", e.Name, e.VMID, e.EmptySince.UTC().Format(time.RFC3339))
		e.Phase, e.Message, e.EmptySince, e.UnderusedSince = v1alpha1.VMPhaseDeleting, "its node was empty", nil, nil
		np.Status.DesiredReplicas--
	}
	soon, notes := p.emptyUnderused(ctx, used, after, min(spare, mostUnderused))
	next, underused = min(next, soon), notes
}

func (p *pass) untilEmptyCheck() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.emptyChecks == nil {
		p.emptyChecks = map[string]emptyCheck{}
	}
	return p.emptyChecks[p.nodePool.Name].next.Sub(p.now())
}

// lastCheck returns the last look for empty nodes.
func (p *pass) lastCheck() emptyCheck {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.emptyChecks[p.nodePool.Name]
}

func cordonedFirst(node *corev1.Node) int {
	if node != nil {
		if _, ours := removingSince(node); ours {
			return 0
		}
	}
	return 1
}

// mayGo reports whether a node may be removed once it is empty: it has been Ready long enough
// for the scheduler to use it, and nobody wants to keep it. While it doesn't offer all it should, the
// pods it was made for can't use it yet.
func (p *pass) mayGo(node *corev1.Node) bool {
	_, ours := removingSince(node)
	if lacks(p.nodePool, node) != "" && p.now().Sub(readySince(node)) < p.joinPatience() {
		return false
	}
	return isNodeReady(node) && p.now().Sub(readySince(node)) >= nodeSettle &&
		!isSet(node, v1alpha1.DoNotDisruptAnnotation) && node.Spec.Unschedulable == ours
}

// removingSince returns since when the operator has kept new pods off a node to remove it.
func removingSince(node *corev1.Node) (since time.Time, ok bool) {
	since, err := time.Parse(time.RFC3339, node.Annotations[removingAnnotation])
	return since, err == nil
}

func (p *pass) cordonEmpty(ctx context.Context, node *corev1.Node) error {
	base := node.DeepCopy()
	node.Spec.Unschedulable = true
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	node.Annotations[removingAnnotation] = p.now().UTC().Format(time.RFC3339)
	// Not when somebody has changed the node meanwhile, for example cordoned it.
	return p.Patch(ctx, node, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// uncordon lets pods on a node again that the operator was about to remove.
func (p *pass) uncordon(ctx context.Context, node *corev1.Node) {
	if node == nil || node.Annotations[removingAnnotation] == "" {
		return
	}
	base := node.DeepCopy()
	node.Spec.Unschedulable = false
	delete(node.Annotations, removingAnnotation)
	if err := p.Patch(ctx, node, client.MergeFrom(base)); client.IgnoreNotFound(err) != nil {
		ctrl.LoggerFrom(ctx).Info("couldn't uncordon node "+node.Name+"; trying again", "error", err.Error())
		p.recheckIn(removingPause)
		return
	}
	ctrl.LoggerFrom(ctx).Info("keeping node " + node.Name + ", which was about to be removed")
}

// keep forgets that a VM's node was empty or underused.
func (p *pass) keep(ctx context.Context, e *v1alpha1.VMStatus, node *corev1.Node) {
	p.uncordon(ctx, node)
	e.EmptySince, e.UnderusedSince = nil, nil
}

// keepAll does that for all VMs. Only those with one of the two times can have been cordoned.
func (p *pass) keepAll(ctx context.Context) {
	for i := range p.nodePool.Status.VMs {
		e := &p.nodePool.Status.VMs[i]
		if e.EmptySince == nil && e.UnderusedSince == nil || e.Phase == v1alpha1.VMPhaseDeleting {
			continue
		}
		node, err := p.kubeNode(ctx, e.Name)
		if err != nil {
			ctrl.LoggerFrom(ctx).Info("couldn't read node "+e.Name+"; trying again", "error", err.Error())
			p.recheckIn(removingPause)
			continue
		}
		p.keep(ctx, e, node)
	}
}

// reopened returns the node a pod gets that began to wait after the operator had cordoned the
// node to remove it, "" when there is none. The node's own pool uncordons it. A pod that waited
// before that didn't want the node while it was open.
func (p *pass) reopened(ctx context.Context, pools []*candidate, pod *corev1.Pod, volumes fit.Volumes) string {
	waits, _ := unschedulable(pod)
	for _, c := range pools {
		for _, node := range c.ready {
			since, ours := removingSince(node)
			// The node is empty, so it offers what a new one would.
			if !ours || waits.Before(since) || !c.emptyTakes(node, pod, volumes) {
				continue
			}
			if c.pool.Name == p.nodePool.Name {
				vms := p.nodePool.Status.VMs
				if at := slices.IndexFunc(vms, func(e v1alpha1.VMStatus) bool { return e.Name == node.Name }); at >= 0 {
					p.keep(ctx, &vms[at], node)
				}
			}
			return node.Name
		}
	}
	return ""
}

// open returns a node without the operator's own cordon.
func open(node *corev1.Node) *corev1.Node {
	if _, ours := removingSince(node); !ours {
		return node
	}
	node = node.DeepCopy()
	node.Spec.Taints = slices.DeleteFunc(node.Spec.Taints, func(t corev1.Taint) bool { return t.Key == corev1.TaintNodeUnschedulable })
	return node
}
