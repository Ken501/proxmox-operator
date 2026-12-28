package fit

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// sized is a kind of VM with twice as much memory in GiB as cores, whose system takes 0.2 cores
// and 0.5 GiB.
func sized(cores int32) Offer {
	return Offer{Shape: Shape{Cores: cores, Memory: resource.MustParse(fmt.Sprintf("%dGi", 2*cores))}, Node: &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
		corev1.ResourceCPU: *resource.NewMilliQuantity(int64(cores)*1000-200, resource.DecimalSI), corev1.ResourceMemory: resource.MustParse(fmt.Sprintf("%dMi", 2048*cores-512)), corev1.ResourcePods: resource.MustParse("110"),
	}}}}
}

// fitting returns the kinds of VMs that each pod fits on.
func fitting(offers []Offer, pods []*corev1.Pod) map[*corev1.Pod][]int {
	places := map[*corev1.Pod][]int{}
	for _, p := range pods {
		for i, o := range offers {
			if o.Shape.Judge(o.Node, p, nil) == nil {
				places[p] = append(places[p], i)
			}
		}
	}
	return places
}

func atMost(n int) func([]int) bool { return func(add []int) bool { return total(add) <= n } }

func TestChoose(t *testing.T) {
	offers := []Offer{sized(2), sized(4), sized(8)}
	many := func(n int, cpu, memory string, change ...func(*corev1.Pod)) []*corev1.Pod {
		var pods []*corev1.Pod
		for i := range n {
			pods = append(pods, pod(cpu, memory, append(slices.Clone(change), named(fmt.Sprintf("%s-%d", cpu, i)))...))
		}
		return pods
	}
	spread := func(domains int32) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			p.Labels = map[string]string{"app": "s"}
			p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{
				MaxSkew: 1, TopologyKey: corev1.LabelHostname, WhenUnsatisfiable: corev1.DoNotSchedule, MinDomains: &domains, LabelSelector: &metav1.LabelSelector{MatchLabels: p.Labels},
			}}
		}
	}
	for name, tt := range map[string]struct {
		pods    []*corev1.Pod
		coming  []int
		most    int
		add     []int
		without int
	}{
		"one small pod":               {pods: many(1, "500m", "512Mi"), most: 9, add: []int{1, 0, 0}},
		"one large pod":               {pods: many(1, "6", "8Gi"), most: 9, add: []int{0, 0, 1}},
		"ten small pods share one":    {pods: many(10, "750m", "1500Mi"), most: 9, add: []int{0, 0, 1}},
		"large and small together":    {pods: append(many(1, "6", "8Gi"), many(2, "500m", "512Mi")...), most: 9, add: []int{0, 0, 1}},
		"the rest gets a small one":   {pods: append(many(1, "7500m", "15Gi"), many(1, "500m", "512Mi")...), most: 9, add: []int{1, 0, 1}},
		"nothing":                     {most: 9, add: []int{0, 0, 0}},
		"one on its way has room":     {pods: many(2, "500m", "512Mi"), coming: []int{0, 1, 0}, most: 9, add: []int{0, 0, 0}},
		"one on its way is too small": {pods: many(1, "6", "8Gi"), coming: []int{2, 0, 0}, most: 9, add: []int{0, 0, 1}},
		"limits":                      {pods: many(3, "6", "8Gi"), most: 2, add: []int{0, 0, 2}, without: 1},
		"no VM allowed":               {pods: many(2, "6", "8Gi"), add: []int{0, 0, 0}, without: 2},
		"few VMs allowed: large ones": {pods: many(8, "1500m", "3Gi"), most: 2, add: []int{0, 0, 2}},
		"replicas that stay apart":    {pods: many(3, "500m", "512Mi", apart("a")), most: 9, add: []int{3, 0, 0}},
		"a group needs a large one":   {pods: many(3, "1", "1Gi", app("g", "default"), near("g")), most: 9, add: []int{0, 1, 0}},
		"with those on their way":     {pods: many(2, "3", "64Mi", spread(3)), coming: []int{2, 0, 0}, most: 9, add: []int{0, 0, 1}},
		"over at least three nodes":   {pods: many(6, "100m", "64Mi", spread(3)), most: 9, add: []int{3, 0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			places := fitting(offers, tt.pods)
			groups, left, err := Join(tt.pods, places, offers, listOf())
			if err != nil || len(left) != 0 {
				t.Fatal(left, err)
			}
			spreads := Spreads{}
			for _, p := range tt.pods {
				if MustSpread(p) {
					if spreads[p], err = SpreadOf(p, nil, listOf()); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tt.coming == nil {
				tt.coming = []int{0, 0, 0}
			}
			add, without := Choose(Sizes{offers, tt.coming, atMost(tt.most)}, tt.pods, places, Ties{Spreads: spreads, Groups: groups})
			if !slices.Equal(add, tt.add) || len(without) != tt.without {
				t.Errorf("Choose = %v, %d without; want %v, %d", add, len(without), tt.add, tt.without)
			}
		})
	}
}

// Random pods: the plan is never worse than with one size, close to the best one there is, and
// stays the same once its VMs are on their way.
func TestChooseRandom(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4)) // the same cases each time
	offers := []Offer{sized(2), sized(4), sized(8)}
	var spent, best, small float64
	worst := 1.0
	for round := range 400 {
		var pods []*corev1.Pod
		for i := range 1 + random.IntN(12) {
			pods = append(pods, pod(fmt.Sprintf("%dm", 100+random.IntN(1700)), fmt.Sprintf("%dMi", 100+random.IntN(3300)), named(fmt.Sprint(i))))
		}
		places := fitting(offers, pods)
		s := Sizes{offers, []int{0, 0, 0}, atMost(12)}
		add, without := Choose(s, pods, places, Ties{})
		if len(without) > 0 {
			t.Fatalf("round %d: %d pods without a VM", round, len(without))
		}
		again, without := Choose(Sizes{offers, add, atMost(12)}, pods, places, Ties{})
		if total(again) != 0 || len(without) != 0 {
			t.Fatalf("round %d: with %v on their way, %v more", round, add, again)
		}
		for i := range offers {
			if vms, left := Pack(offers[i].Node, pods, Ties{}, 0, 12); left == 0 {
				alone := []int{0, 0, 0}
				alone[i] = vms
				if s.cost(add) > s.cost(alone)+1e-9 {
					t.Fatalf("round %d: %v costs more than %v", round, add, alone)
				}
				if i == 0 {
					small += s.cost(alone)
				}
			}
		}
		least := s.cost(add)
		for a := range 13 {
			for b := range 7 {
				for c := range 4 {
					try := []int{a, b, c}
					if cost := s.cost(try); cost < least-1e-9 && holdsAll(offers, try, pods) {
						least = cost
					}
				}
			}
		}
		spent, best, worst = spent+s.cost(add), best+least, max(worst, s.cost(add)/least)
	}
	t.Logf("cost: %.3f of the best on average, %.2f at worst; %.2f of small VMs only", spent/best, worst, spent/small)
	if spent/best > 1.1 {
		t.Errorf("on average, the plans cost %.2f times as much as the best ones", spent/best)
	}
}

// holdsAll tries every way to put the pods on the VMs.
func holdsAll(offers []Offer, vms []int, pods []*corev1.Pod) bool {
	var free []map[corev1.ResourceName]int64
	left := map[corev1.ResourceName]int64{}
	for i, n := range vms {
		for range n {
			free = append(free, amounts(offers[i].Node.Status.Allocatable))
			left = sum(left, free[len(free)-1])
		}
	}
	want := map[corev1.ResourceName]int64{}
	for _, p := range pods {
		want = sum(want, amounts(requests(p)))
	}
	if !holds(left, want) {
		return false
	}
	sorted := slices.Clone(pods)
	slices.SortFunc(sorted, func(a, b *corev1.Pod) int {
		x, y := requests(a), requests(b)
		return y.Memory().Cmp(*x.Memory())
	})
	tries := 0
	var place func(i int) bool
	place = func(i int) bool {
		if i == len(sorted) {
			return true
		}
		if tries++; tries > 20000 {
			return false
		}
		need := amounts(requests(sorted[i]))
		for at, f := range free {
			if !holds(f, need) || slices.ContainsFunc(free[:at], func(o map[corev1.ResourceName]int64) bool {
				return o[corev1.ResourceCPU] == f[corev1.ResourceCPU] && o[corev1.ResourceMemory] == f[corev1.ResourceMemory]
			}) {
				continue
			}
			for name, n := range need {
				f[name] -= n
			}
			if place(i + 1) {
				return true
			}
			for name, n := range need {
				f[name] += n
			}
		}
		return false
	}
	return place(0)
}

func BenchmarkChoose(b *testing.B) {
	offers := []Offer{sized(2), sized(4), sized(8)}
	var pods []*corev1.Pod
	for i := range 2000 {
		pods = append(pods, pod(fmt.Sprintf("%dm", 100+i%900), "256Mi", named(fmt.Sprint(i))))
	}
	places := fitting(offers, pods)
	for b.Loop() {
		Choose(Sizes{offers, []int{0, 0, 0}, atMost(2000)}, pods, places, Ties{})
	}
}
