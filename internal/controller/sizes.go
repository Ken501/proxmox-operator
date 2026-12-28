package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/fit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Node pools whose VMs for pending pods can have several sizes. The plan, which is in the status
// before any VM is created, is made anew in each check from the pods that wait then: until a VM
// exists, a better one can take its place.

// divide fills in how many of the candidate's VMs on their way have which size. Arriving are those
// that exist, and stuck those of them that should have joined long ago.
func (c *candidate) divide(arriving, stuck []int) {
	active := len(activeVMs(c.pool.Status.VMs))
	for i := range c.kinds {
		c.kinds[i].coming, c.kinds[i].begun = arriving[i], arriving[i]-stuck[i]
	}
	c.kinds[c.kindOf(poolSize(c.pool))].coming += max(0, int(ptrValue(c.pool.Spec.Replicas))-active)
}

// kindOf returns the kind of VM with a size. For a size that the node pool no longer has, it is
// the largest one that isn't larger.
func (c *candidate) kindOf(size vmSize) int {
	best := 0
	for i, k := range c.kinds {
		if k.size.cores <= size.cores && k.size.mib <= size.mib {
			best = i
		}
	}
	return best
}

// takesMore reports whether another pod can count on a VM of a kind.
func (c *candidate) takesMore(i int) bool {
	if len(c.kinds) == 1 {
		return c.room > 0 || c.coming > 0
	}
	one := make([]int, len(c.kinds))
	one[i] = 1
	return c.kinds[i].coming > 0 || c.may(one)
}

// emptyTakes reports whether a pod fits on one of the candidate's nodes while that is empty. It
// then offers what a new one of its size would.
func (c *candidate) emptyTakes(node *corev1.Node, pod *corev1.Pod, volumes fit.Volumes) bool {
	at := 0
	for i, k := range c.kinds {
		if own := k.offer.Shape.Labels; node.Labels[cpuLabel] == own[cpuLabel] && node.Labels[memoryLabel] == own[memoryLabel] {
			at = i
		}
	}
	k := c.kinds[at]
	return k.offer.Shape.Judge(k.offer.Node, pod, volumes) == nil
}

func (c *candidate) sizes(coming func(kind) int, may func(add []int) bool) fit.Sizes {
	s := fit.Sizes{May: may}
	for _, k := range c.kinds {
		s.Offers, s.Coming = append(s.Offers, k.offer), append(s.Coming, coming(k))
	}
	return s
}

// owners returns the node pool of each kind of VM that takers counts.
func owners(pools []*candidate) (owner []*candidate) {
	for _, c := range pools {
		for range c.kinds {
			owner = append(owner, c)
		}
	}
	return owner
}

func offersOf(pools []*candidate) (out []fit.Offer) {
	for _, c := range pools {
		for _, k := range c.kinds {
			out = append(out, k.offer)
		}
	}
	return out
}

// placesIn returns which of a node pool's kinds of VMs each pod fits on.
func placesIn(pools []*candidate, c *candidate, places map[*corev1.Pod][]int) map[*corev1.Pod][]int {
	first := slices.Index(owners(pools), c)
	out := make(map[*corev1.Pod][]int, len(places))
	for pod, all := range places {
		for _, i := range all {
			if i >= first && i < first+len(c.kinds) {
				out[pod] = append(out[pod], i-first)
			}
		}
	}
	return out
}

// allowed reports whether a node pool's limits allow new VMs, by their number of each kind, on
// top of the VMs that exist and the replicas.
func allowed(np *v1alpha1.VMNodePool, nodes []proxmox.Resource, kinds []kind, add []int) bool {
	l := np.Spec.Limits
	if l == nil || l.MaxVMs == nil {
		return false // the API server doesn't accept this together with scaling
	}
	active := len(activeVMs(np.Status.VMs))
	missing := max(0, int(ptrValue(np.Spec.Replicas))-active)
	size := poolSize(np)
	n, cores, memory := missing, int64(missing)*int64(size.cores), int64(missing)*size.bytes()
	for i, k := range kinds {
		n += add[i]
		cores += int64(add[i]) * int64(k.size.cores)
		memory += int64(add[i]) * k.size.bytes()
	}
	if used := np.Status.Resources; used != nil {
		cores, memory = cores+int64(used.Cores), memory+used.Memory.Value()
	}
	return active+n <= int(*l.MaxVMs) && (l.Cores == nil || cores <= int64(*l.Cores)) && (l.Memory == nil || memory <= l.Memory.Value()) &&
		int64(n) <= freePlaces(np, nodes)
}

// planned returns how many VMs of each kind the status plans, without those of sizes that the
// node pool no longer has.
func (c *candidate) planned() []int {
	n := make([]int, len(c.kinds))
	for _, v := range c.pool.Status.PlannedVMs {
		if i := slices.IndexFunc(c.kinds, func(k kind) bool { return k.size == sizeOfPlan(v) }); i >= 0 {
			n[i] += int(v.Count)
		}
	}
	return n
}

func sizeOfPlan(v v1alpha1.PlannedVMs) vmSize { return vmSize{v.Cores, mib(v.Memory)} }

// chooseSizes plans the VMs that the pods need. It returns the pods that are left to wait for
// them, how many VMs that is more than before, how many pods the limits leave without a VM, and
// the plan as text.
func (p *pass) chooseSizes(ctx context.Context, c *candidate, pods []*corev1.Pod, places map[*corev1.Pod][]int, ties fit.Ties, left map[*corev1.Pod]string) (mine []*corev1.Pod, more, without int, plan string, err error) {
	np := p.nodePool
	coming := c.sizes(func(k kind) int { return k.coming }, c.may)
	before := c.planned()
	add, rest := fit.Choose(coming, pods, places, ties)
	if sum(add) > 0 && sum(coming.Coming)+sum(before) == 0 {
		// Whether a VM helped can only be told once all have arrived.
		if pods = p.withoutTried(pods, ties.Groups, left); len(pods) == 0 {
			return nil, 0, 0, "", nil
		}
		add, rest = fit.Choose(coming, pods, places, ties)
	}
	if sum(add) > 0 && p.cic != nil && p.problem == nil {
		full, err := p.kindsWithoutRoom(ctx, c)
		if err != nil {
			return nil, 0, 0, "", err
		}
		// When there is no room for any, the pool is out of room, and place says why.
		if len(full) > 0 && len(full) < len(c.kinds) {
			coming.May = func(add []int) bool {
				return !slices.ContainsFunc(full, func(i int) bool { return add[i] > 0 }) && c.may(add)
			}
			unlimited := rest
			add, rest = fit.Choose(coming, pods, places, ties)
			wait := map[*corev1.Pod]bool{}
			for _, pod := range rest {
				if !slices.Contains(unlimited, pod) {
					wait[pod] = true
					left[pod] = "no Proxmox node has room for a VM of a size that it fits on now"
				}
			}
			gone := func(pod *corev1.Pod) bool { return wait[pod] }
			pods, rest = slices.DeleteFunc(slices.Clone(pods), gone), slices.DeleteFunc(rest, gone)
		}
	}
	if p.settling && sum(add) < sum(before) { // the pods that settle may need them
		add = before
	}
	np.Status.PlannedVMs = nil
	var sizes []string
	for i, n := range slices.Backward(add) { // the large ones first: it's hardest to find room for them
		if n > 0 {
			size := c.kinds[i].size
			np.Status.PlannedVMs = append(np.Status.PlannedVMs, v1alpha1.PlannedVMs{VMSize: v1alpha1.VMSize{Cores: size.cores, Memory: *size.memory()}, Count: int32(n)}) //nolint:gosec // at most maxVMs
			sizes = append(sizes, fmt.Sprintf("%d with %s", n, size))
		}
	}
	more = max(0, sum(add)-sum(before))
	c.coming = sum(coming.Coming) + sum(add) - more
	np.Status.DesiredReplicas = int32(p.fixed() + sum(add) - more) //nolint:gosec // the caller adds more
	return pods, more, len(rest), "; to create now: " + strings.Join(sizes, ", "), nil
}

// kindsWithoutRoom returns the kinds of VMs that no Proxmox node can take now.
func (p *pass) kindsWithoutRoom(ctx context.Context, c *candidate) (full []int, err error) {
	around, err := p.lookAround(ctx)
	if err != nil {
		return nil, err
	}
	for i, k := range c.kinds {
		if _, _, err := p.place(around, k.size); err != nil {
			full = append(full, i)
		}
	}
	return full, nil
}

// fixed returns how many VMs the node pool has whatever the plan is.
func (p *pass) fixed() int {
	return max(len(activeVMs(p.nodePool.Status.VMs)), int(ptrValue(p.nodePool.Spec.Replicas)))
}

// trimPlan takes VMs out of the plan that the node pool no longer wants, or whose size it no
// longer has.
func (p *pass) trimPlan() {
	np := p.nodePool
	sizes, room := sizesOf(np), target(np)-p.fixed()
	var plan []v1alpha1.PlannedVMs
	for _, v := range np.Status.PlannedVMs {
		v.Count = min(v.Count, int32(max(0, room))) //nolint:gosec // at most maxVMs
		if len(sizes) > 1 && v.Count > 0 && slices.Contains(sizes, sizeOfPlan(v)) {
			plan = append(plan, v)
			room -= int(v.Count)
		}
	}
	np.Status.PlannedVMs = plan
}

// nextSize returns the size of the next VM to create. With several sizes, there is none for a VM
// that is neither planned nor one of the replicas: the next check says what the pods need.
func (p *pass) nextSize() (vmSize, bool) {
	np := p.nodePool
	if len(np.Status.PlannedVMs) > 0 {
		return sizeOfPlan(np.Status.PlannedVMs[0]), true
	}
	return poolSize(np), len(sizesOf(np)) == 1 || len(activeVMs(np.Status.VMs)) < int(ptrValue(np.Spec.Replicas))
}

// takePlanned takes a VM that is being created out of the plan.
func (p *pass) takePlanned(size vmSize) {
	plan := p.nodePool.Status.PlannedVMs
	if len(plan) == 0 || sizeOfPlan(plan[0]) != size {
		return
	}
	if plan[0].Count--; plan[0].Count == 0 {
		p.nodePool.Status.PlannedVMs = plan[1:]
	}
}

func sum(list []int) int {
	n := 0
	for _, v := range list {
		n += v
	}
	return n
}
