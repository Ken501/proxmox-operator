package controller

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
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
	if !replacesOutdated(np) && !slices.ContainsFunc(np.Status.VMs, func(e v1alpha1.VMStatus) bool { return requested(&e) }) {
		np.Status.ExtraVMs = 0
		if !p.stopReplacing(ctx, "it isn't to be replaced any more") {
			p.recheckIn(removingPause)
			return
		}
		meta.RemoveStatusCondition(&np.Status.Conditions, v1alpha1.ConditionReplacing)
		return
	}
	c := p.replaceNext(ctx)
	c.Type, c.ObservedGeneration, c.LastTransitionTime = v1alpha1.ConditionReplacing, np.Generation, metav1.NewTime(p.now())
	meta.SetStatusCondition(&np.Status.Conditions, c)
	if p.allStay && np.Status.ExtraVMs > 0 {
		p.removeIdle(ctx)
	}
}

// removeIdle deletes the new VM of a replacement that runs no pods when no outdated VM could go for
// longer than pods have to leave a node. The next one is created when one can go again.
func (p *pass) removeIdle(ctx context.Context) {
	np := p.nodePool
	c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionReplacing) // False since none could go
	if p.now().Sub(c.LastTransitionTime.Time) <= p.DrainTimeout || len(activeVMs(np.Status.VMs)) <= target(np) {
		return
	}
	kept, err := p.protected(ctx, np.Status.VMs)
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("couldn't look for nodes to keep; trying again", "error", err.Error())
		return
	}
	for _, i := range activeVMs(np.Status.VMs) {
		e := &np.Status.VMs[i]
		if _, offline := p.offline[int(e.VMID)]; offline || mustGo(np, e) || kept[e.Name] {
			continue
		}
		var pods corev1.PodList
		if err := p.Reader.List(ctx, &pods, client.MatchingFields{"spec.nodeName": e.Name}); err != nil {
			ctrl.LoggerFrom(ctx).Info("couldn't list the pods on node "+e.Name+"; trying again", "error", err.Error())
			return
		}
		if slices.ContainsFunc(pods.Items, func(pod corev1.Pod) bool { return movable(&pod) }) {
			continue
		}
		p.event(ctx, e, normal, "ReplacingStopped", "deleting VM %s (VMID %d): it runs no pods, and no outdated VM can go for now", e.Name, e.VMID)
		e.Phase, e.Message, e.EmptySince, e.UnderusedSince = v1alpha1.VMPhaseDeleting, "no outdated VM can go for now", nil, nil
		np.Status.ExtraVMs = 0
		return
	}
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
		if mustGo(np, &vms[i]) {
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
		return waiting("%d VM(s) to replace stay for now: the pool has more VMs than it should", outdated)
	}
	if n := p.leavingVMs(); n > 0 {
		return working("%d VM(s) to replace left; waiting until %d VM(s) are deleted", outdated, n)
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
			p.preferOthers(ctx, o.node, mustGo(np, e))
		}
		if !mustGo(np, e) {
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
		case o.node != nil && o.node.Spec.Unschedulable && !requested(e):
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
		if !later && len(active) <= target(np) { // one that is there already is up to removeIdle
			np.Status.ExtraVMs = 0
		}
		p.allStay = true
		return waiting("%d VM(s) to replace stay for now: %s", outdated, list(stay, "; "))
	}
	// Budgets are about what the operator does by itself, not about what somebody asks for.
	if p.mayRemove(v1alpha1.DisruptionOutdated, len(active)) < 1 {
		if moving != nil && !requested(moving.vm) {
			p.giveUp(ctx, *moving, "disruption.budgets keep it")
			moving = nil
		}
		may = slices.DeleteFunc(may, func(o old) bool { return !requested(o.vm) })
	}
	if moving == nil && len(may) == 0 {
		p.allStay = true
		return waiting("%d VM(s) to replace stay for now: disruption.budgets keep them", outdated)
	}
	slices.SortStableFunc(may, func(a, b old) int { // the requested ones first, then those that don't work, then the oldest
		if x, y := requested(a.vm), requested(b.vm); x != y {
			if x {
				return -1
			}
			return 1
		}
		return cmp.Or(min(deletionRank(*a.vm), 2)-min(deletionRank(*b.vm), 2), createdAt(*a.vm, p.now()).Compare(createdAt(*b.vm, p.now())))
	})

	// VMs with fixed names can't be there twice, so with these the old one goes first. The same
	// goes for PCI devices when there is no other one.
	oldFirst := len(np.Spec.VMNames) > 0
	if !oldFirst && moving == nil && np.Status.ExtraVMs == 0 {
		first, err := p.holding(ctx, may)
		if err != nil {
			return unknown(v1alpha1.ReasonReadError, "looking for free PCI devices: %v", err)
		}
		if oldFirst = len(first) > 0; oldFirst {
			may = first
		}
	}
	if moving == nil && np.Status.ExtraVMs == 0 && !oldFirst && len(active) <= target(np) {
		if p.waiting {
			return waiting("%d VM(s) to replace stay for now: pods are waiting for VMs, and these come first", outdated)
		}
		if len(active) < target(np) {
			return waiting("%d VM(s) to replace stay for now: the pool doesn't have all of its VMs yet", outdated)
		}
		if msg := p.notUp(vms, active, nodeOf, len(nodes.Items) > 0); msg != "" {
			return waiting("%d VM(s) to replace stay for now: %s", outdated, msg)
		}
		next, why := p.nextToGo(ctx, may)
		if next == nil { // a new VM would only stand idle
			return waiting("%d VM(s) to replace stay for now: %s", outdated, list(append(why, stay...), "; "))
		}
		p.extraFor = next
		np.Status.ExtraVMs = 1 // withoutExtra takes it back when limits or room don't allow it
		return working("%d VM(s) to replace left; creating a new one", outdated)
	}
	if len(active) < wanted(np) {
		if moving == nil {
			p.extraFor, _ = p.nextToGo(ctx, may)
		}
		return working("%d VM(s) to replace left; creating a new one", outdated)
	}
	if msg := p.notUp(vms, active, nodeOf, len(nodes.Items) > 0); msg != "" {
		if moving != nil {
			p.giveUp(ctx, *moving, msg)
		}
		return working("%d VM(s) to replace left; no other goes yet: %s", outdated, msg)
	}

	if moving != nil {
		return p.replaceMoving(ctx, *moving, outdated, working)
	}
	var why []string
	for _, o := range may {
		if msg := p.noOtherNode(ctx, o.vm); msg != "" {
			why = append(why, fmt.Sprintf("%s: %s", o.vm.Name, msg))
			continue
		}
		if o.node == nil || askedAndBroken(o) {
			p.replaced(ctx, o.vm)
			return working("%d VM(s) to replace left", outdated-1)
		}
		if err := p.mayEmpty(ctx, o); err != nil {
			why = append(why, fmt.Sprintf("%s: %v", o.vm.Name, err))
			continue
		}
		if err := p.cordonToReplace(ctx, o.node); err != nil {
			ctrl.LoggerFrom(ctx).Info("couldn't cordon the outdated node "+o.node.Name+"; trying again", "error", err.Error())
			return working("%d VM(s) to replace left; cordoning node %s", outdated, o.node.Name)
		}
		p.movedNow(o.vm.Name)
		o.vm.EmptySince, o.vm.UnderusedSince = nil, nil
		p.recheckIn(removingPause)
		p.event(ctx, o.vm, normal, "ReplacingOutdated", "moving the pods off node %s: %s", o.node.Name, whyReplaced(o.vm))
		return working("%d VM(s) to replace left; moving the pods off node %s", outdated, o.node.Name)
	}
	p.allStay = true
	return waiting("%d VM(s) to replace stay for now: %s", outdated, list(append(why, stay...), "; "))
}

// replaceMoving goes on with a node that is being emptied.
func (p *pass) replaceMoving(ctx context.Context, o old, outdated int, working func(string, ...any) metav1.Condition) metav1.Condition {
	if askedAndBroken(o) {
		p.replaced(ctx, o.vm)
		return working("%d VM(s) to replace left", outdated-1)
	}
	since, _ := replacingSince(o.node)
	took := p.now().Sub(since)
	if took > p.DrainTimeout {
		p.movedNow(o.vm.Name) // the pause begins now
		p.giveUp(ctx, o, "its pods couldn't leave within "+p.DrainTimeout.String())
		return working("%d VM(s) to replace left; node %s stays for now, because its pods couldn't leave within %s", outdated, o.node.Name, p.DrainTimeout)
	}
	if took < removingPause {
		p.recheckIn(removingPause - took)
		return working("%d VM(s) to replace left; moving the pods off node %s", outdated, o.node.Name)
	}
	left, blocked, err := p.evictPods(ctx, o.node, since)
	p.recheckIn(removingPause)
	switch {
	case err != nil:
		ctrl.LoggerFrom(ctx).Info("couldn't move all pods off node "+o.node.Name+"; trying again", "error", err.Error())
		return working("%d VM(s) to replace left; moving the pods off node %s: %v", outdated, o.node.Name, err)
	case len(blocked) > 0:
		return working("%d VM(s) to replace left; %d pod(s) are still on node %s; a PodDisruptionBudget holds %s", outdated, left, o.node.Name, list(blocked, ", "))
	case left > 0:
		return working("%d VM(s) to replace left; %d pod(s) are still on node %s", outdated, left, o.node.Name)
	}
	p.replaced(ctx, o.vm)
	return working("%d VM(s) to replace left", outdated-1)
}

// replaced marks an outdated VM for deletion.
func (p *pass) replaced(ctx context.Context, e *v1alpha1.VMStatus) {
	p.event(ctx, e, normal, "ReplacingOutdated", "deleting VM %s (VMID %d): %s", e.Name, e.VMID, whyReplaced(e))
	e.Phase, e.Message, e.EmptySince, e.UnderusedSince = v1alpha1.VMPhaseDeleting, "it is being replaced", nil, nil
	p.nodePool.Status.ExtraVMs = 0
}

// whyReplaced says why a VM is replaced, for events.
func whyReplaced(e *v1alpha1.VMStatus) string {
	if slices.Contains(e.Outdated, v1alpha1.OutdatedMaintenance) {
		return fmt.Sprintf("Proxmox node %s is under maintenance", e.Node)
	}
	if requested(e) {
		return "the annotation " + v1alpha1.ReplaceAnnotation + " asks for it"
	}
	return fmt.Sprintf("the VM is outdated %v", e.Outdated)
}

// notUp says which up-to-date VM can't take pods yet, "" when all can.
func (p *pass) notUp(vms []v1alpha1.VMStatus, active []int, nodeOf func(*v1alpha1.VMStatus) *corev1.Node, joined bool) string {
	for _, i := range active {
		e := &vms[i]
		if mustGo(p.nodePool, e) {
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
		} else if joined {
			if name := lacks(p.nodePool, node); name != "" {
				return fmt.Sprintf("the Kubernetes node of the new VM %s doesn't offer %s yet", e.Name, name)
			}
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
	if o.node == nil || askedAndBroken(o) {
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

// haveRoom returns which of the pods has no room on the other nodes and on more, nil when all have.
func (p *pass) haveRoom(ctx context.Context, from *corev1.Node, pods []*corev1.Pod, more ...fit.Target) error {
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
	targets := more
	for i := range nodes.Items {
		if node := &nodes.Items[i]; node.Name != from.Name && isNodeReady(node) && !node.Spec.Unschedulable {
			targets = append(targets, fit.Target{Free: fit.Free(node, on[node.Name]), Pods: on[node.Name]})
		}
	}
	return p.haveRoomOn(ctx, pods, targets)
}

// haveRoomOn is haveRoom for some nodes. Pods whose rules the operator can't judge are left to the
// scheduler, as long as there is a node that takes them at all.
func (p *pass) haveRoomOn(ctx context.Context, pods []*corev1.Pod, targets []fit.Target) error {
	var judged, others []*corev1.Pod
	for _, pod := range pods {
		if fit.Movable(pod, true) == nil {
			judged = append(judged, pod)
		} else {
			others = append(others, pod)
		}
	}
	volumes := p.volumes(ctx)
	// A VM from spec.vmNames comes back with its name, and what is pinned to it can run there again.
	if len(p.nodePool.Spec.VMNames) == 0 {
		if err := fit.Admitted(others, targets, volumes); err != nil {
			return err
		}
	}
	if len(judged) == 0 {
		return nil
	}
	return fit.Move(judged, targets, volumes, true)
}

// freesName reports whether an outdated VM is being deleted whose name from spec.vmNames the next
// VM gets.
func (p *pass) freesName() bool {
	return slices.ContainsFunc(p.nodePool.Status.VMs, func(e v1alpha1.VMStatus) bool {
		_, offline := p.offline[int(e.VMID)] // that may take days
		return e.Phase == v1alpha1.VMPhaseDeleting && mustGo(p.nodePool, &e) && !offline && slices.Contains(p.nodePool.Spec.VMNames, e.Name)
	})
}

// nextToGo returns the first of the VMs whose pods may leave once there is room for them, or why
// those of each must stay. It asks the API server about the pods of no more VMs than it needs to.
func (p *pass) nextToGo(ctx context.Context, may []old) (next *v1alpha1.VMStatus, why []string) {
	for _, o := range may {
		move, err := p.podsToMove(ctx, o)
		if err == nil {
			err = p.wouldHaveRoom(ctx, o, move)
		}
		if err == nil {
			err = p.mayEvict(ctx, move)
		}
		if err == nil {
			return o.vm, nil
		}
		why = append(why, fmt.Sprintf("%s: %v", o.vm.Name, err))
	}
	return nil, why
}

// wouldHaveRoom returns which of a node's pods wouldn't have room once there is a new node as well,
// for example because its volume is tied to the node, or the VMs are smaller now.
func (p *pass) wouldHaveRoom(ctx context.Context, o old, move []*corev1.Pod) error {
	if len(move) == 0 {
		return nil
	}
	var on corev1.PodList
	if err := p.Reader.List(ctx, &on, client.MatchingFields{"spec.nodeName": o.node.Name}); err != nil {
		return err
	}
	// Those of DaemonSets run on the new node too.
	stay := slices.DeleteFunc(on.Items, func(pod corev1.Pod) bool { return movable(&pod) })
	node := fit.Free(p.nodeInPlaceOf(o), stay)
	// It usually has room for all of them, and then the other nodes don't matter.
	if p.haveRoomOn(ctx, move, []fit.Target{{Free: node, Pods: stay}}) == nil {
		return nil
	}
	return p.haveRoom(ctx, o.node, move, fit.Target{Free: node, Pods: stay})
}

// nodeInPlaceOf returns what the Kubernetes node of the VM that replaces an outdated one will be like:
// as the old one, with what the node pool says now.
func (p *pass) nodeInPlaceOf(o old) *corev1.Node {
	np := p.nodePool
	node := o.node.DeepCopy()
	node.Name, node.Spec = "(new)", corev1.NodeSpec{} // without a name, rules about it would count as met
	delete(node.Labels, corev1.LabelHostname)
	if k := np.Spec.Kubernetes; k != nil {
		maps.Copy(node.Labels, k.Labels)
		node.Spec.Taints = k.Taints
	}
	was, size := sizeOf(np, o.vm), p.stillOffered(o.vm)
	maps.Copy(node.Labels, vmLabels(np, v1alpha1.VMStatus{}, size))
	delete(node.Labels, vmidLabel)
	if slices.Contains(o.vm.Outdated, v1alpha1.OutdatedMaintenance) {
		delete(node.Labels, proxmoxNodeLabel) // otherwise it may get the same one
	}
	for name, more := range map[corev1.ResourceName]*resource.Quantity{
		corev1.ResourceCPU:    resource.NewQuantity(int64(size.cores-was.cores), resource.DecimalSI),
		corev1.ResourceMemory: resource.NewQuantity((size.mib-was.mib)<<20, resource.BinarySI),
	} {
		if q, ok := node.Status.Allocatable[name]; ok {
			q.Add(*more)
			node.Status.Allocatable[name] = q
		}
	}
	return node
}

// extraSize is the size of the VM that takes the place of an outdated one, if the pool still has
// VMs of this size: that of the one that goes next, or of the oldest when that isn't known.
func (p *pass) extraSize() vmSize {
	oldest := p.extraFor
	if oldest != nil {
		return p.stillOffered(oldest)
	}
	for _, i := range activeVMs(p.nodePool.Status.VMs) {
		e := &p.nodePool.Status.VMs[i]
		if mustGo(p.nodePool, e) && (oldest == nil || createdAt(*e, p.now()).Before(createdAt(*oldest, p.now()))) {
			oldest = e
		}
	}
	if oldest != nil {
		return p.stillOffered(oldest)
	}
	return poolSize(p.nodePool)
}

// stillOffered returns a VM's size, or the pool's own when it no longer has that one.
func (p *pass) stillOffered(e *v1alpha1.VMStatus) vmSize {
	if size := sizeOf(p.nodePool, e); slices.Contains(sizesOf(p.nodePool), size) {
		return size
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
	n := 0
	for i := range np.Status.VMs {
		if mustGo(np, &np.Status.VMs[i]) {
			n++
		}
	}
	c := notReady(v1alpha1.ReasonWaiting, "%d VM(s) to replace stay for now: a new one can't be created: %s", n, p.limit)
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
	ours := node.Annotations[removingAnnotation] != "" || node.Annotations[drainedForAnnotation] != ""
	if base.Spec.Unschedulable && !ours {
		node.Annotations[cordonedAnnotation] = "true"
	}
	delete(node.Annotations, removingAnnotation)
	delete(node.Annotations, drainedForAnnotation)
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
	_, o.node.Spec.Unschedulable = o.node.Annotations[cordonedAnnotation]
	delete(o.node.Annotations, cordonedAnnotation)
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
