package controller

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/fit"
)

// Pending pods go to another node pool while no Proxmox node can take a VM of the first one, or
// while its VMs fail.
// All of it follows from the pools' status, so that every pool comes to the same result, also
// in a replica that has just taken over.

const (
	// roomPatience is how long a node pool must have been out of room before pods go elsewhere.
	// Room often comes back soon, for example when a VM has just been deleted.
	roomPatience = time.Minute
	// roomRequeue is how often a pool that is out of room looks again.
	roomRequeue = time.Minute
	// elsewherePatience is how long a VM of another pool may take to run the pods that went
	// there. After that, a pool that has room again takes them back.
	elsewherePatience = 30 * time.Minute
	// failuresAllowed is how many times in a row creating VMs may fail before pods go elsewhere.
	failuresAllowed = 3
	// failingFor is how long pods then go elsewhere. After that, the pool is tried again.
	failingFor = 30 * time.Minute
	// failingMore is by how much that is extended while VMs of other pools start for the pods.
	failingMore = 3 * time.Minute
)

// outOfRoom reports whether no Proxmox node has been able to take another VM of a node pool for
// a while. After a change of the spec, this holds until checkRoom has looked: pods that went
// elsewhere must not come back before.
func (p *pass) outOfRoom(np *v1alpha1.VMNodePool) bool {
	c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionOutOfRoom)
	return c != nil && c.Status == metav1.ConditionTrue && p.now().Sub(c.LastTransitionTime.Time) >= roomPatience
}

// failing reports whether VMs of a node pool couldn't be created several times in a row, and it
// isn't time to try again yet.
func (p *pass) failing(np *v1alpha1.VMNodePool) bool {
	f := np.Status.CreateFailures
	return f != nil && f.AvoidUntil != nil && p.now().Before(f.AvoidUntil.Time)
}

// joinPatience is how long after its creation a VM may still have no node. Storage that is so
// slow that VMs need longer also needs a higher VMReadyTimeout.
func (p *pass) joinPatience() time.Duration {
	return 2 * cmp.Or(p.VMReadyTimeout, DefaultVMReadyTimeout)
}

// countFailure records in the status that a VM couldn't be created, for the other pools and for
// a replica that takes over.
func (p *pass) countFailure(e v1alpha1.VMStatus, msg string) {
	np := p.nodePool
	if p.deleting || !scalesForPods(np) {
		return
	}
	f := np.Status.CreateFailures
	if f == nil {
		f = &v1alpha1.CreateFailures{}
		np.Status.CreateFailures = f
	}
	if f.Count == 0 || createdAt(e, p.now()).After(f.LastTime.Time) { // else it began before the last failure
		f.Count++
	}
	f.LastTime, f.Message = metav1.NewTime(p.now()), msg
	if f.Count >= failuresAllowed {
		f.AvoidUntil = &metav1.Time{Time: p.now().Add(failingFor)}
	}
}

// assign chooses a node pool for each pod, from its places. A pool that is out of room, or whose VMs fail, keeps the pods that no
// other pool takes, and those that its VMs on their way have a place for as well. The others go
// to the next pool that fits.
// moved has the pools they go to, by the name of the one they leave.
func assign(pools []*candidate, places map[*corev1.Pod][]int, pods []*corev1.Pod, ties fit.Ties) (chosen map[*corev1.Pod]*candidate, moved map[string][]*candidate) {
	chosen, moved = map[*corev1.Pod]*candidate{}, map[string][]*candidate{}
	owner := owners(pools)
	full := map[*candidate][]*corev1.Pod{}
	for _, pod := range pods {
		c := owner[places[pod][0]]
		chosen[pod] = c
		if c.full {
			full[c] = append(full[c], pod)
		}
	}
	if len(full) == 0 {
		return chosen, moved
	}
	for c, pods := range full {
		var stay, may []*corev1.Pod
		to := map[*corev1.Pod]*candidate{}
		for _, pod := range pods {
			if i := slices.IndexFunc(places[pod], func(i int) bool { return !owner[i].full }); i >= 0 {
				to[pod], may = owner[places[pod][i]], append(may, pod)
			} else {
				stay = append(stay, pod)
			}
		}
		var out []*corev1.Pod
		if len(c.kinds) == 1 {
			_, out = fit.Split(c.kinds[0].offer.Node, stay, may, ties, c.begun)
		} else {
			_, out = fit.Choose(c.sizes(func(k kind) int { return k.begun }, func([]int) bool { return false }), append(stay, may...), placesIn(pools, c, places), ties)
			out = slices.DeleteFunc(out, func(pod *corev1.Pod) bool { return to[pod] == nil })
		}
		for _, pod := range out {
			chosen[pod] = to[pod]
			if from := c.pool.Name; !slices.Contains(moved[from], to[pod]) {
				moved[from] = append(moved[from], to[pod])
			}
		}
	}
	return chosen, moved
}

// afterScaling completes the status with what scale found out about room for the VMs that pending
// pods need.
func (p *pass) afterScaling(ctx context.Context) {
	np := p.nodePool
	if p.deleting {
		return
	}
	if !scalesForPods(np) {
		meta.RemoveStatusCondition(&np.Status.Conditions, v1alpha1.ConditionOutOfRoom)
		return
	}
	if c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionScaling); c != nil && p.waiting && p.limit != "" && len(activeVMs(np.Status.VMs)) < target(np) {
		s := *c
		s.Status, s.Reason = metav1.ConditionFalse, v1alpha1.ReasonLimitReached
		s.Message += "; not all of the VMs can be created now: " + p.limit
		meta.SetStatusCondition(&np.Status.Conditions, s)
	}
	p.checkRoom(ctx)
	p.checkFailures()
}

// checkFailures says in the condition ScalingForPendingPods why pods go elsewhere, and gives VMs
// that start for them in other pools the time to do so.
func (p *pass) checkFailures() {
	np := p.nodePool
	c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionScaling)
	if c == nil || !p.podsRead {
		return
	}
	var why []string
	if f := np.Status.CreateFailures; p.failing(np) {
		if more := p.now().Add(failingMore); f.AvoidUntil.Time.Before(more) && len(p.working()) > 0 {
			f.AvoidUntil = &metav1.Time{Time: more}
		}
		why = append(why, fmt.Sprintf("creating VMs failed %d times in a row, so pods go to other pools that fit until %s; the last error: %s", f.Count, f.AvoidUntil.UTC().Format(time.RFC3339), f.Message))
	}
	if len(p.stuck) > 0 {
		why = append(why, fmt.Sprintf("%s created more than %s ago and still without a Kubernetes node, so pods go to other pools that fit; see the HostConfig", list(p.stuck, ", "), p.joinPatience()))
	}
	if len(p.lacking) > 0 {
		why = append(why, fmt.Sprintf("more than %s after their creation, nodes don't offer what kubernetes.extendedResources says: %s, so pods go to other pools that fit; see the device plugin", p.joinPatience(), list(p.lacking, ", ")))
	}
	if len(why) == 0 {
		return
	}
	s := *c
	s.Status, s.Reason, s.Message = metav1.ConditionFalse, v1alpha1.ReasonVMsFail, strings.Join(append(why, s.Message), "; ")
	meta.SetStatusCondition(&np.Status.Conditions, s)
}

// checkRoom keeps the condition OutOfRoom. It begins when a VM couldn't be created, and ends
// when there is room for one, also while none is missing: the pods may have gone elsewhere.
func (p *pass) checkRoom(ctx context.Context) {
	np := p.nodePool
	reason, why := v1alpha1.ReasonNoRoom, p.roomless
	if why == "" {
		if meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionOutOfRoom) == nil {
			return
		}
		p.recheckIn(roomRequeue)
		if p.cic == nil || p.problem != nil || !p.podsRead {
			return // it can't tell; the pool gets no pods, or keeps those it has
		}
		around, err := p.lookAround(ctx)
		if err != nil {
			ctrl.LoggerFrom(ctx).Info("couldn't look for room on the Proxmox nodes; trying again", "error", err.Error())
			return
		}
		if _, _, err := p.place(around, sizesOf(np)[0]); err != nil {
			why = err.Error()
		} else if names := p.working(); len(names) > 0 {
			// Taking the pods back now would give them a second VM.
			reason, why = v1alpha1.ReasonPodsElsewhere, "there is room again, and the pods that wait get VMs of "+strings.Join(names, ", ")
		} else {
			meta.RemoveStatusCondition(&np.Status.Conditions, v1alpha1.ConditionOutOfRoom)
			return
		}
	}
	p.recheckIn(roomRequeue)
	meta.SetStatusCondition(&np.Status.Conditions, metav1.Condition{
		Type: v1alpha1.ConditionOutOfRoom, Status: metav1.ConditionTrue, Reason: reason, Message: why, ObservedGeneration: np.Generation,
		LastTransitionTime: metav1.NewTime(p.now()), // kept while the condition stays true
	})
}

// working returns the names of the pools that the pods went to, without those that something
// keeps from creating VMs, or whose VMs should have taken the pods long ago.
func (p *pass) working() []string {
	var names []string
	for _, c := range p.outside {
		vms, conditions := c.pool.Status.VMs, c.pool.Status.Conditions
		started := slices.ContainsFunc(activeVMs(vms), func(i int) bool { return p.now().Sub(createdAt(vms[i], p.now())) < elsewherePatience })
		if !started && target(c.pool) <= len(activeVMs(vms)) && !p.justFull() {
			continue
		}
		if meta.IsStatusConditionTrue(conditions, v1alpha1.ConditionOutOfRoom) || c.broken() || p.failing(c.pool) {
			continue
		}
		if ready := meta.FindStatusCondition(conditions, v1alpha1.ConditionReady); ready != nil && ready.Status == metav1.ConditionFalse && ready.Reason != v1alpha1.ReasonProvisioning {
			continue
		}
		names = append(names, c.pool.Name)
	}
	slices.Sort(names)
	return names
}

// justFull reports whether pods have only just begun to go elsewhere, so that the other pools
// may not have seen it yet.
func (p *pass) justFull() bool {
	c := meta.FindStatusCondition(p.nodePool.Status.Conditions, v1alpha1.ConditionOutOfRoom)
	return c != nil && p.now().Sub(c.LastTransitionTime.Time) < roomPatience+2*demandRequeue
}
