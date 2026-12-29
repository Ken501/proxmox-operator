package controller

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/fit"
)

// Replacing outdated VMs, one at a time: the pool gets one VM more, and once that is up, an
// outdated one is emptied and deleted. Nothing goes while an up-to-date VM isn't Ready, so a
// configuration that doesn't work costs no more than one VM.

// replacingAnnotation is since when a node has been cordoned because its VM is being replaced.
// It isn't removingAnnotation: a pod that waits doesn't get such a node back.
const replacingAnnotation = "pvekit.dev/replacing-since"

// outdatedTaint makes the scheduler prefer other nodes, so that pods that are moved don't land on
// a node that goes next.
var outdatedTaint = corev1.Taint{Key: "pvekit.dev/outdated", Effect: corev1.TaintEffectPreferNoSchedule}

// notOutdated is why a node stays after a change was taken back.
const notOutdated = "its VM isn't outdated any more"

func replacesOutdated(np *v1alpha1.VMNodePool) bool {
	return np.Spec.Disruption.Outdated == v1alpha1.OutdatedReplace
}

// wanted is how many VMs a node pool should have now, with the one more while it replaces one.
func wanted(np *v1alpha1.VMNodePool) int { return target(np) + int(np.Status.ExtraVMs) }

func replacingSince(node *corev1.Node) (since time.Time, ok bool) {
	since, err := time.Parse(time.RFC3339, node.Annotations[replacingAnnotation])
	return since, err == nil
}

// old is an outdated VM that may go.
type old struct {
	vm   *v1alpha1.VMStatus
	node *corev1.Node // nil when it has none
}

// replaceOutdated takes the replacement of outdated VMs one step further, and says in the
// condition ReplacingOutdated what it does or waits for.
func (p *pass) replaceOutdated(ctx context.Context) {
	np := p.nodePool
	if p.deleting {
		return
	}
	if !replacesOutdated(np) {
		np.Status.ExtraVMs = 0
		if !p.stopReplacing(ctx, "disruption.outdated isn't Replace any more") {
			p.recheckIn(removingPause)
			return
		}
		meta.RemoveStatusCondition(&np.Status.Conditions, v1alpha1.ConditionReplacing)
		return
	}
	c := p.replaceNext(ctx)
	c.Type, c.ObservedGeneration = v1alpha1.ConditionReplacing, np.Generation
	meta.SetStatusCondition(&np.Status.Conditions, c)
}

func (p *pass) replaceNext(ctx context.Context) metav1.Condition {
	np := p.nodePool
	working := func(format string, args ...any) metav1.Condition {
		c := notReady(v1alpha1.ReasonReplacing, format, args...)
		c.Status = metav1.ConditionTrue
		return c
	}
	waiting := func(format string, args ...any) metav1.Condition {
		return notReady(v1alpha1.ReasonWaiting, format, args...)
	}
	switch {
	case p.DrainTimeout <= 0:
		return notReady(v1alpha1.ReasonNotAllowed, "outdated VMs stay: draining nodes is turned off (the Helm value drainTimeout)")
	case p.cic == nil || p.problem != nil:
		return waiting("the configuration isn't ready, see the condition Ready")
	case scalesForPods(np) && !p.podsRead:
		return waiting("it isn't known whether pods need the nodes, see the condition ScalingForPendingPods")
	}

	vms := np.Status.VMs
	active := activeVMs(vms)
	outdated := 0
	for _, i := range active {
		if len(vms[i].Outdated) > 0 {
			outdated++
		}
	}
	if outdated == 0 {
		np.Status.ExtraVMs = 0
		if !p.stopReplacing(ctx, notOutdated) {
			p.recheckIn(removingPause)
			return waiting("no VM is outdated any more; letting pods on all nodes again")
		}
		return notReady(v1alpha1.ReasonUpToDate, "no VM is outdated")
	}
	p.recheckIn(demandRequeue)
	if len(active) > wanted(np) {
		return waiting("%d outdated VM(s) stay for now: the pool has more VMs than it should", outdated)
	}
	if len(active) < len(vms) {
		return working("%d outdated VM(s) left; waiting until %d VM(s) are deleted", outdated, len(vms)-len(active))
	}

	var nodes corev1.NodeList
	if err := p.Reader.List(ctx, &nodes, client.MatchingLabels{nodePoolLabel: np.Name}); err != nil {
		return unknown(v1alpha1.ReasonReadError, "listing nodes: %v", err)
	}
	nodeOf := func(e *v1alpha1.VMStatus) *corev1.Node {
		if at := slices.IndexFunc(nodes.Items, func(n corev1.Node) bool { return n.Name == e.Name }); at >= 0 {
			return &nodes.Items[at]
		}
		return nil
	}
	kept, err := p.protected(ctx, vms)
	if err != nil {
		return unknown(v1alpha1.ReasonReadError, "looking for nodes to keep: %v", err)
	}
	var may []old
	var moving *old
	var stay []string
	_, on := consolidateAfter(np)
	goesByItself := scalesForPods(np) && on && target(np) > int(ptrValue(np.Spec.Replicas))
	later := false // some may be tried again after a while
	for _, i := range active {
		e := &vms[i]
		o := old{e, nodeOf(e)}
		ours := false
		if o.node != nil {
			_, ours = replacingSince(o.node)
			p.preferOthers(ctx, o.node, len(e.Outdated) > 0)
		}
		if len(e.Outdated) == 0 {
			if ours {
				p.giveUp(ctx, o, notOutdated)
			}
			continue
		}
		_, offline := p.offline[int(e.VMID)]
		switch {
		case kept[e.Name]:
			if ours {
				p.giveUp(ctx, o, "it is protected by "+v1alpha1.DoNotDisruptAnnotation)
			}
			stay = append(stay, e.Name+" is protected by "+v1alpha1.DoNotDisruptAnnotation)
		case offline:
			stay = append(stay, e.Name+": "+e.Message)
		case ours:
			moving = &o
		case o.node != nil && o.node.Spec.Unschedulable:
			stay = append(stay, e.Name+": its node is cordoned")
		case e.EmptySince != nil && goesByItself:
			stay = append(stay, e.Name+" is empty and goes without being replaced")
		case !p.mayMoveAgain(e.Name):
			later = true
			stay = append(stay, e.Name+" was tried a short time ago")
		default:
			may = append(may, o)
		}
	}
	if moving == nil && len(may) == 0 {
		if !later {
			np.Status.ExtraVMs = 0
		}
		return waiting("%d outdated VM(s) stay for now: %s", outdated, list(stay, "; "))
	}
	if p.mayRemove(v1alpha1.DisruptionOutdated, len(active)) < 1 {
		if moving != nil {
			p.giveUp(ctx, *moving, "disruption.budgets keep it")
		}
		return waiting("%d outdated VM(s) stay for now: disruption.budgets keep them", outdated)
	}
	slices.SortStableFunc(may, func(a, b old) int { // the ones that don't work first, then the oldest
		return cmp.Or(min(deletionRank(*a.vm), 2)-min(deletionRank(*b.vm), 2), createdAt(*a.vm, p.now()).Compare(createdAt(*b.vm, p.now())))
	})

	// VMs with fixed names can't be there twice, so with these the old one goes first.
	if moving == nil && np.Status.ExtraVMs == 0 && len(np.Spec.VMNames) == 0 && len(active) <= target(np) {
		if p.waiting {
			return waiting("%d outdated VM(s) stay for now: pods are waiting for VMs, and these come first", outdated)
		}
		if len(active) < target(np) {
			return waiting("%d outdated VM(s) stay for now: the pool doesn't have all of its VMs yet", outdated)
		}
		if msg := p.notUp(vms, active, nodeOf, len(nodes.Items) > 0); msg != "" {
			return waiting("%d outdated VM(s) stay for now: %s", outdated, msg)
		}
		var why []string
		for _, o := range may {
			if _, err := p.podsToMove(ctx, o); err != nil {
				why = append(why, fmt.Sprintf("%s: %v", o.vm.Name, err))
			}
		}
		if len(why) == len(may) { // a new VM would only stand idle
			return waiting("%d outdated VM(s) stay for now: %s", outdated, list(append(why, stay...), "; "))
		}
		np.Status.ExtraVMs = 1 // withoutExtra takes it back when limits or room don't allow it
		return working("%d outdated VM(s) left; creating a new one", outdated)
	}
	if len(active) < wanted(np) {
		return working("%d outdated VM(s) left; creating a new one", outdated)
	}
	if msg := p.notUp(vms, active, nodeOf, len(nodes.Items) > 0); msg != "" {
		if moving != nil {
			p.giveUp(ctx, *moving, msg)
		}
		return working("%d outdated VM(s) left; no other goes yet: %s", outdated, msg)
	}

	if moving != nil {
		return p.replaceMoving(ctx, *moving, outdated, working)
	}
	var why []string
	for _, o := range may {
		if o.node == nil {
			p.replaced(ctx, o.vm)
			return working("%d outdated VM(s) left", outdated-1)
		}
		if err := p.mayEmpty(ctx, o); err != nil {
			why = append(why, fmt.Sprintf("%s: %v", o.vm.Name, err))
			continue
		}
		if err := p.cordonToReplace(ctx, o.node); err != nil {
			ctrl.LoggerFrom(ctx).Info("couldn't cordon the outdated node "+o.node.Name+"; trying again", "error", err.Error())
			return working("%d outdated VM(s) left; cordoning node %s", outdated, o.node.Name)
		}
		p.movedNow(o.vm.Name)
		o.vm.EmptySince, o.vm.UnderusedSince = nil, nil
		p.recheckIn(removingPause)
		p.event(ctx, o.vm, normal, "ReplacingOutdated", "moving the pods off node %s: its VM is outdated", o.node.Name)
		return working("%d outdated VM(s) left; moving the pods off node %s", outdated, o.node.Name)
	}
	return waiting("%d outdated VM(s) stay for now: %s", outdated, list(append(why, stay...), "; "))
}

// replaceMoving goes on with a node that is being emptied.
func (p *pass) replaceMoving(ctx context.Context, o old, outdated int, working func(string, ...any) metav1.Condition) metav1.Condition {
	since, _ := replacingSince(o.node)
	took := p.now().Sub(since)
	if took > p.DrainTimeout {
		p.movedNow(o.vm.Name) // the pause begins now
		p.giveUp(ctx, o, "its pods couldn't leave within "+p.DrainTimeout.String())
		return working("%d outdated VM(s) left; node %s stays for now, because its pods couldn't leave within %s", outdated, o.node.Name, p.DrainTimeout)
	}
	if took < removingPause {
		p.recheckIn(removingPause - took)
		return working("%d outdated VM(s) left; moving the pods off node %s", outdated, o.node.Name)
	}
	left, blocked, err := p.evictPods(ctx, o.node)
	p.recheckIn(removingPause)
	switch {
	case err != nil:
		ctrl.LoggerFrom(ctx).Info("couldn't move all pods off node "+o.node.Name+"; trying again", "error", err.Error())
		return working("%d outdated VM(s) left; moving the pods off node %s: %v", outdated, o.node.Name, err)
	case len(blocked) > 0:
		return working("%d outdated VM(s) left; %d pod(s) are still on node %s; a PodDisruptionBudget holds %s", outdated, left, o.node.Name, list(blocked, ", "))
	case left > 0:
		return working("%d outdated VM(s) left; %d pod(s) are still on node %s", outdated, left, o.node.Name)
	}
	p.replaced(ctx, o.vm)
	return working("%d outdated VM(s) left", outdated-1)
}

// replaced marks an outdated VM for deletion.
func (p *pass) replaced(ctx context.Context, e *v1alpha1.VMStatus) {
	p.event(ctx, e, normal, "ReplacingOutdated", "deleting VM %s (VMID %d): it was outdated (%v)", e.Name, e.VMID, e.Outdated)
	e.Phase, e.Message, e.EmptySince, e.UnderusedSince = v1alpha1.VMPhaseDeleting, "it was outdated", nil, nil
	p.nodePool.Status.ExtraVMs = 0
}

// notUp says which up-to-date VM can't take pods yet, "" when all can.
func (p *pass) notUp(vms []v1alpha1.VMStatus, active []int, nodeOf func(*v1alpha1.VMStatus) *corev1.Node, joined bool) string {
	for _, i := range active {
		e := &vms[i]
		if len(e.Outdated) > 0 {
			continue
		}
		if e.Phase != v1alpha1.VMPhaseReady {
			return fmt.Sprintf("the new VM %s isn't Ready: %s", e.Name, cmp.Or(e.Message, string(e.Phase)))
		}
		if why, ok := p.offline[int(e.VMID)]; ok {
			return fmt.Sprintf("the new VM %s isn't there: %s", e.Name, why)
		}
		if node := nodeOf(e); joined && (node == nil || !isNodeReady(node) || p.now().Sub(readySince(node)) < nodeSettle) {
			return fmt.Sprintf("the Kubernetes node of the new VM %s isn't Ready, or only since a moment ago", e.Name)
		}
	}
	return ""
}

// mayEmpty returns why the pods on a node can't leave it, nil when they can. Whether each finds
// a place is up to the scheduler: there is a new node for them.
func (p *pass) mayEmpty(ctx context.Context, o old) error {
	move, err := p.podsToMove(ctx, o)
	if err != nil {
		return err
	}
	if err := p.haveRoom(ctx, o.node, move); err != nil {
		return err
	}
	return p.mayEvict(ctx, move)
}

// podsToMove returns the pods that leave a VM's node before the VM is replaced, or why one of them
// must stay, wherever there is room.
func (p *pass) podsToMove(ctx context.Context, o old) ([]*corev1.Pod, error) {
	if o.node == nil {
		return nil, nil
	}
	var pods corev1.PodList
	if err := p.Reader.List(ctx, &pods, client.MatchingFields{"spec.nodeName": o.node.Name}); err != nil {
		return nil, err
	}
	var move []*corev1.Pod
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !movable(pod) || pod.DeletionTimestamp != nil {
			continue
		}
		if err := fit.Replaceable(pod, p.nodePool.Spec.Disruption.DeleteEmptyDirData); err != nil {
			return nil, fmt.Errorf("pod %s/%s: %w", pod.Namespace, pod.Name, err)
		}
		move = append(move, pod)
	}
	return move, nil
}

// haveRoom returns which of the pods has no room on the other nodes, nil when all have. Pods
// whose rules the operator can't judge are left to the scheduler.
func (p *pass) haveRoom(ctx context.Context, from *corev1.Node, pods []*corev1.Pod) error {
	pods = slices.DeleteFunc(slices.Clone(pods), func(pod *corev1.Pod) bool { return fit.Movable(pod, true) != nil })
	if len(pods) == 0 {
		return nil
	}
	var nodes corev1.NodeList
	var all corev1.PodList
	if err := p.Reader.List(ctx, &nodes); err != nil {
		return err
	}
	if err := p.Reader.List(ctx, &all); err != nil {
		return err
	}
	on := map[string][]corev1.Pod{}
	for _, pod := range all.Items {
		on[pod.Spec.NodeName] = append(on[pod.Spec.NodeName], pod)
	}
	var targets []fit.Target
	for i := range nodes.Items {
		if node := &nodes.Items[i]; node.Name != from.Name && isNodeReady(node) && !node.Spec.Unschedulable {
			targets = append(targets, fit.Target{Free: fit.Free(node, on[node.Name]), Pods: on[node.Name]})
		}
	}
	return fit.Move(pods, targets, p.volumes(ctx), true)
}

// freesName reports whether an outdated VM is being deleted whose name from spec.vmNames the next
// VM gets.
func (p *pass) freesName() bool {
	return replacesOutdated(p.nodePool) && slices.ContainsFunc(p.nodePool.Status.VMs, func(e v1alpha1.VMStatus) bool {
		return e.Phase == v1alpha1.VMPhaseDeleting && len(e.Outdated) > 0 && slices.Contains(p.nodePool.Spec.VMNames, e.Name)
	})
}

// extraSize is the size of the VM that takes the place of an outdated one: that of the oldest,
// if the pool still has VMs of this size.
func (p *pass) extraSize() vmSize {
	var oldest *v1alpha1.VMStatus
	for _, i := range activeVMs(p.nodePool.Status.VMs) {
		e := &p.nodePool.Status.VMs[i]
		if len(e.Outdated) > 0 && (oldest == nil || createdAt(*e, p.now()).Before(createdAt(*oldest, p.now()))) {
			oldest = e
		}
	}
	if oldest != nil {
		if size := sizeOf(p.nodePool, oldest); slices.Contains(sizesOf(p.nodePool), size) {
			return size
		}
	}
	return poolSize(p.nodePool)
}

// withoutExtra gives up the one VM more when it can't be created now. The pool has all the VMs
// it needs, so that is no problem of the pool.
func (p *pass) withoutExtra() {
	np := p.nodePool
	if p.limit == "" || np.Status.ExtraVMs == 0 || len(activeVMs(np.Status.VMs)) != target(np) {
		return
	}
	c := notReady(v1alpha1.ReasonWaiting, "%d outdated VM(s) stay for now: a new one can't be created: %s", np.Status.OutdatedVMs, p.limit)
	c.Type, c.ObservedGeneration = v1alpha1.ConditionReplacing, np.Generation
	meta.SetStatusCondition(&np.Status.Conditions, c)
	np.Status.ExtraVMs, p.limit, p.roomless = 0, "", ""
}

func (p *pass) cordonToReplace(ctx context.Context, node *corev1.Node) error {
	base := node.DeepCopy()
	node.Spec.Unschedulable = true
	if node.Annotations == nil {
		node.Annotations = map[string]string{}
	}
	delete(node.Annotations, removingAnnotation)
	node.Annotations[replacingAnnotation] = p.now().UTC().Format(time.RFC3339)
	return p.Patch(ctx, node, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
}

// preferOthers sets or removes outdatedTaint on a node. done is false when that failed; the
// next pass tries again.
func (p *pass) preferOthers(ctx context.Context, node *corev1.Node, others bool) (done bool) {
	is := func(t corev1.Taint) bool { return t.MatchTaint(&outdatedTaint) }
	if slices.ContainsFunc(node.Spec.Taints, is) == others {
		return true
	}
	base := node.DeepCopy()
	if others {
		node.Spec.Taints = append(node.Spec.Taints, outdatedTaint)
	} else {
		node.Spec.Taints = slices.DeleteFunc(node.Spec.Taints, is)
	}
	// The lock keeps taints that somebody else sets at the same time.
	if err := p.Patch(ctx, node, client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})); client.IgnoreNotFound(err) != nil {
		ctrl.LoggerFrom(ctx).Info("couldn't change the taint "+outdatedTaint.Key+" of node "+node.Name+"; trying again", "error", err.Error())
		base.DeepCopyInto(node)
		p.recheckIn(removingPause)
		return false
	}
	return true
}

// giveUp lets pods on a node again whose VM was being replaced.
func (p *pass) giveUp(ctx context.Context, o old, why string) (done bool) {
	base := o.node.DeepCopy()
	o.node.Spec.Unschedulable = false
	delete(o.node.Annotations, replacingAnnotation)
	if err := p.Patch(ctx, o.node, client.MergeFrom(base)); client.IgnoreNotFound(err) != nil {
		ctrl.LoggerFrom(ctx).Info("couldn't uncordon node "+o.node.Name+"; trying again", "error", err.Error())
		p.recheckIn(removingPause)
		return false
	}
	p.event(ctx, o.vm, normal, "ReplacingStopped", "node %s stays for now: %s", o.node.Name, why)
	return true
}

// stopReplacing lets pods on all nodes again whose VMs were being replaced. The condition says
// whether there can be any, so that other pools don't ask for their nodes. done is false when
// one couldn't be reached.
func (p *pass) stopReplacing(ctx context.Context, why string) (done bool) {
	np := p.nodePool
	if c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionReplacing); c == nil || c.Reason == v1alpha1.ReasonUpToDate {
		return true
	}
	done = true
	for i := range np.Status.VMs {
		e := &np.Status.VMs[i]
		if e.Phase == v1alpha1.VMPhaseDeleting {
			continue
		}
		node, err := p.kubeNode(ctx, e.Name)
		if err != nil {
			ctrl.LoggerFrom(ctx).Info("couldn't read node "+e.Name+"; trying again", "error", err.Error())
			done = false
			continue
		}
		if node != nil {
			if _, ours := replacingSince(node); ours {
				done = p.giveUp(ctx, old{e, node}, why) && done
			}
			done = p.preferOthers(ctx, node, false) && done
		}
	}
	return done
}
