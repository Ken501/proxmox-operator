package controller

import (
	"context"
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

// Pending pods go to another node pool while no Proxmox node can take a VM of the first one.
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
)

// outOfRoom reports whether no Proxmox node has been able to take another VM of a node pool for
// a while. After a change of the spec, this holds until checkRoom has looked: pods that went
// elsewhere must not come back before.
func (p *pass) outOfRoom(np *v1alpha1.VMNodePool) bool {
	c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionOutOfRoom)
	return c != nil && c.Status == metav1.ConditionTrue && p.now().Sub(c.LastTransitionTime.Time) >= roomPatience
}

// assign chooses a node pool for each pod. A pool that is out of room keeps the pods that no
// other pool takes, and those that its VMs on their way have a place for as well. The others go
// to the next pool that fits.
// moved has the pools they go to, by the name of the one they leave. The pods that no pool
// takes go to left.
func assign(pools []*candidate, pods []*corev1.Pod, volumes fit.Volumes, left map[*corev1.Pod]string) (chosen map[*corev1.Pod]*candidate, moved map[string][]*candidate) {
	chosen, moved = map[*corev1.Pod]*candidate{}, map[string][]*candidate{}
	full := map[*candidate][]*corev1.Pod{}
	for _, pod := range pods {
		c, why := choose(pools, pod, volumes)
		if c == nil {
			left[pod] = why
			continue
		}
		chosen[pod] = c
		if c.full {
			full[c] = append(full[c], pod)
		}
	}
	if len(full) == 0 {
		return chosen, moved
	}
	others := slices.DeleteFunc(slices.Clone(pools), func(c *candidate) bool { return c.full })
	for c, pods := range full {
		var stay, may []*corev1.Pod
		to := map[*corev1.Pod]*candidate{}
		for _, pod := range pods {
			if other, _ := choose(others, pod, volumes); other != nil {
				to[pod], may = other, append(may, pod)
			} else {
				stay = append(stay, pod)
			}
		}
		_, out := fit.Split(c.node, stay, may, c.begun)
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
	if p.roomless == "" && len(p.tryPods) > 0 {
		// Without room there was no try: another pool may add a VM for these pods at once.
		p.triedFor(p.tryPods, p.tryAgain)
	}
	if c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionScaling); c != nil && p.waiting && p.limit != "" && len(activeVMs(np.Status.VMs)) < target(np) {
		s := *c
		s.Status, s.Reason = metav1.ConditionFalse, v1alpha1.ReasonLimitReached
		s.Message += "; not all of the VMs can be created now: " + p.limit
		meta.SetStatusCondition(&np.Status.Conditions, s)
	}
	p.checkRoom(ctx)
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
		if _, _, err := p.place(around); err != nil {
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
		if meta.IsStatusConditionTrue(conditions, v1alpha1.ConditionOutOfRoom) {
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
