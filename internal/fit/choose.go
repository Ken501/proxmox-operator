package fit

import (
	"cmp"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"
)

// Choosing between several sizes of VMs, for all waiting pods together.

// Sizes are the kinds of VMs that Choose can take.
type Sizes struct {
	Offers []Offer
	// Coming is how many VMs of each are on their way.
	Coming []int
	// May reports whether the limits allow these new VMs, by their number of each kind.
	May func(add []int) bool
}

// Choose returns how many new VMs of each kind the pods need, besides the coming ones, and the
// pods that the limits leave without a place. Each pod must have passed Judge for the offers that
// places has for it.
//
// It looks for the VMs with the least memory and cores in total. The plans it compares are: the
// VMs whose resources the pods use best, one after another, from all kinds and from each kind
// alone. That isn't always the best plan there is, but it never costs more than one with a
// single kind of VM.
func Choose(sizes Sizes, pods []*corev1.Pod, places map[*corev1.Pod][]int, ties Ties) (add []int, without []*corev1.Pod) {
	kinds := make([]int, len(sizes.Offers))
	for i := range kinds {
		kinds[i] = i
	}
	// The VMs on their way take their pods by the same rule that chose them. Any other one could
	// leave a pod over, and add a VM too many.
	_, rest := sizes.plan(kinds, pods, places, ties, 0, func(add []int) bool {
		return !slices.ContainsFunc(kinds, func(i int) bool { return add[i] > sizes.Coming[i] })
	})
	coming := total(sizes.Coming)
	add, without = sizes.plan(kinds, rest, places, ties, coming, sizes.May)
	if len(kinds) == 1 || len(rest) == 0 {
		return add, without
	}
	for _, i := range kinds {
		other, left := sizes.plan([]int{i}, rest, places, ties, coming, sizes.May)
		if cmp.Or(cmp.Compare(len(left), len(without)), cmp.Compare(sizes.cost(other), sizes.cost(add)), cmp.Compare(total(other), total(add))) < 0 {
			add, without = other, left
		}
	}
	return add, without
}

// plan adds one VM after another, always the one whose resources the pods left use best. There
// is how many other new VMs there are.
func (s Sizes) plan(kinds []int, pods []*corev1.Pod, places map[*corev1.Pod][]int, ties Ties, there int, may func(add []int) bool) (add []int, without []*corev1.Pod) {
	add = make([]int, len(s.Offers))
	related := related(pods, ties.Spreads)
	sizes, items := make([]map[corev1.ResourceName]int64, len(s.Offers)), make([][]item, len(s.Offers))
	for _, i := range kinds {
		sizes[i] = amounts(s.Offers[i].Node.Status.Allocatable)
		items[i] = itemsOf(sizes[i], slices.DeleteFunc(slices.Clone(pods), func(p *corev1.Pod) bool { return !slices.Contains(places[p], i) }), ties, related)
	}
	placed := make(map[*corev1.Pod]bool, len(pods))
	for len(placed) < len(pods) {
		best, used := -1, 0.0
		var taken []item
		for _, i := range kinds {
			more := slices.Clone(add)
			more[i]++
			if !may(more) {
				continue
			}
			items[i] = slices.DeleteFunc(items[i], func(it item) bool { return placed[it.pods[0].pod] })
			on := fill(sizes[i], items[i], there+total(more), related)
			if share := s.used(i, on); len(on) > 0 && (best < 0 || share > used) {
				best, used, taken = i, share, on
			}
		}
		if best < 0 {
			break
		}
		add[best]++
		for _, it := range taken {
			for _, p := range it.pods {
				placed[p.pod] = true
			}
		}
	}
	return add, slices.DeleteFunc(slices.Clone(pods), func(p *corev1.Pod) bool { return placed[p] })
}

// fill returns which of the items a new VM takes, when there are so many VMs.
func fill(size map[corev1.ResourceName]int64, items []item, vms int, related bool) (on []item) {
	v := vm{free: maps.Clone(size)}
	for _, it := range items {
		if v.admits(it, vms) {
			v.add(it, related)
			on = append(on, it)
		}
	}
	return on
}

// used returns which share of a VM the items on it request, from 0 to 1. What the system and the
// DaemonSets use is unused in this sense.
func (s Sizes) used(kind int, on []item) float64 {
	var cpu, memory int64
	for _, it := range on {
		cpu, memory = cpu+it.want[corev1.ResourceCPU], memory+it.want[corev1.ResourceMemory]
	}
	shape := s.Offers[kind].Shape
	return (float64(cpu)/float64(shape.Cores)/1000 + float64(memory)/float64(shape.Memory.Value())) / 2
}

// cost is what VMs take from Proxmox: cores and memory, each in terms of the largest kind.
func (s Sizes) cost(vms []int) float64 {
	var cores, memory, mostCores, mostMemory float64
	for i, n := range vms {
		c, m := float64(s.Offers[i].Shape.Cores), float64(s.Offers[i].Shape.Memory.Value())
		cores, memory = cores+float64(n)*c, memory+float64(n)*m
		mostCores, mostMemory = max(mostCores, c), max(mostMemory, m)
	}
	return cores/mostCores + memory/mostMemory
}

func total(vms []int) int {
	n := 0
	for _, v := range vms {
		n += v
	}
	return n
}
