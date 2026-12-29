package fit

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// near makes a pod run next to pods with the given label app.
func near(app string, change ...func(*corev1.PodAffinityTerm)) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		term := corev1.PodAffinityTerm{TopologyKey: corev1.LabelHostname, LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}}}
		for _, f := range change {
			f(&term)
		}
		if p.Spec.Affinity == nil {
			p.Spec.Affinity = &corev1.Affinity{}
		}
		if p.Spec.Affinity.PodAffinity == nil {
			p.Spec.Affinity.PodAffinity = &corev1.PodAffinity{}
		}
		a := p.Spec.Affinity.PodAffinity
		a.RequiredDuringSchedulingIgnoredDuringExecution = append(a.RequiredDuringSchedulingIgnoredDuringExecution, term)
	}
}

func named(name string) func(*corev1.Pod) { return func(p *corev1.Pod) { p.Name = name } }

func listOf(on ...corev1.Pod) Pods {
	return func(namespace string, match labels.Selector) ([]corev1.Pod, error) {
		return slices.DeleteFunc(slices.Clone(on), func(p corev1.Pod) bool {
			return namespace != "" && p.Namespace != namespace || !match.Matches(labels.Set(p.Labels))
		}), nil
	}
}

func offered(cpu string, daemons ...appsv1.DaemonSet) Offer {
	return Offer{Shape: Shape{DaemonSets: daemons}, Node: &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourcePods: resource.MustParse("110"),
	}}}}
}

func TestJoin(t *testing.T) {
	is := func(name string) func(*corev1.Pod) { return app(name, "default") }
	many := func(n int, prefix, cpu string, change ...func(*corev1.Pod)) []*corev1.Pod {
		var pods []*corev1.Pod
		for i := range n {
			pods = append(pods, pod(cpu, "64Mi", append(slices.Clone(change), named(fmt.Sprintf("%s-%d", prefix, i)))...))
		}
		return pods
	}
	on := func(node string, change ...func(*corev1.Pod)) corev1.Pod {
		p := pod("1", "64Mi", change...)
		p.Spec.NodeName = node
		return *p
	}
	done := on("node-1", is("web"))
	done.Status.Phase = corev1.PodSucceeded
	agent := appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "agent"}}
	agent.Spec.Template.Labels = map[string]string{"app": "agent"}
	elsewhere := *agent.DeepCopy()
	elsewhere.Spec.Template.Spec.NodeSelector = map[string]string{"pool": "other"}

	for name, tt := range map[string]struct {
		pods    []*corev1.Pod
		on      []corev1.Pod
		daemons []appsv1.DaemonSet
		vms     int    // of 4 CPUs
		left    int    // pods that no VM helps
		why     string // part of the reason for one of them
	}{
		"next to one that waits too":     {pods: append(many(1, "web", "1", is("web")), many(1, "log", "1", near("web"))...), vms: 1},
		"found in any order":             {pods: append(many(1, "a", "1", near("web")), many(1, "web", "1", is("web"))...), vms: 1},
		"a chain":                        {pods: append(append(many(1, "a", "1", is("a"), near("b")), many(1, "b", "1", is("b"), near("c"))...), many(1, "c", "1", is("c"))...), vms: 1},
		"a circle never starts":          {pods: append(many(1, "a", "1", is("a"), near("b")), many(1, "b", "1", is("b"), near("a"))...), left: 2, why: "none of the pods"},
		"its own kind, from zero":        {pods: many(4, "web", "1", is("web"), near("web")), vms: 1},
		"more than one VM holds":         {pods: many(6, "web", "1", is("web"), near("web")), vms: 1, left: 2, why: "no VM has room"},
		"its own kind runs elsewhere":    {pods: many(2, "web", "1", is("web"), near("web")), on: []corev1.Pod{on("node-1", is("web"))}, left: 2, why: "on other nodes"},
		"what it needs runs elsewhere":   {pods: many(1, "log", "1", near("web")), on: []corev1.Pod{on("node-1", is("web"))}, left: 1, why: "on other nodes"},
		"runs, and another one waits":    {pods: append(many(1, "web", "1", is("web")), many(1, "log", "1", near("web"))...), on: []corev1.Pod{on("node-1", is("web"))}, vms: 1},
		"finished ones don't count":      {pods: many(2, "web", "1", is("web"), near("web")), on: []corev1.Pod{done}, vms: 1},
		"a waiting one isn't running":    {pods: many(2, "web", "1", is("web"), near("web")), on: []corev1.Pod{on("", is("web"))}, vms: 1},
		"nothing to run next to":         {pods: many(1, "log", "1", near("web")), left: 1, why: "none of the pods"},
		"in another namespace":           {pods: append(many(1, "web", "1", app("web", "other")), many(1, "log", "1", near("web"))...), vms: 1, left: 1, why: "none of the pods"},
		"in all namespaces":              {pods: append(many(1, "web", "1", app("web", "other")), many(1, "log", "1", near("web", func(t *corev1.PodAffinityTerm) { t.NamespaceSelector = &metav1.LabelSelector{} }))...), vms: 1},
		"runs in one of all namespaces":  {pods: many(1, "log", "1", near("web", func(t *corev1.PodAffinityTerm) { t.NamespaceSelector = &metav1.LabelSelector{} })), on: []corev1.Pod{on("node-1", app("web", "other"))}, left: 1, why: "on other nodes"},
		"one pod must match all terms":   {pods: append(append(many(1, "a", "1", is("a")), many(1, "b", "1", is("b"))...), many(1, "c", "1", near("a"), near("b"))...), vms: 1, left: 1, why: "none of the pods"},
		"divided over several":           {pods: append(many(3, "web", "2", is("web"), apart("web")), many(3, "cache", "2", is("cache"), apart("cache"), near("web"))...), vms: 3},
		"kept apart from what it needs":  {pods: append(many(1, "web", "1", is("web")), many(1, "log", "1", apart("web"), near("web"))...), vms: 1, left: 1, why: "anti-affinity"},
		"others fill the VM":             {pods: append(many(2, "web", "1", is("web"), near("web")), many(2, "plain", "1", is("plain"))...), vms: 1},
		"two groups":                     {pods: append(many(3, "a", "1", is("a"), near("a")), many(3, "b", "1", is("b"), near("b"))...), vms: 2},
		"next to a DaemonSet's":          {pods: many(5, "web", "1", near("agent")), daemons: []appsv1.DaemonSet{agent}, vms: 2},
		"a DaemonSet that isn't there":   {pods: many(1, "web", "1", near("agent")), daemons: []appsv1.DaemonSet{elsewhere}, left: 1, why: "none of the pods"},
		"a DaemonSet that runs already":  {pods: many(1, "web", "1", near("agent")), daemons: []appsv1.DaemonSet{agent}, on: []corev1.Pod{on("node-1", is("agent"))}, vms: 1},
		"only pods without such a rule":  {pods: many(2, "web", "3", is("web")), vms: 2},
		"without a selector: no pod":     {pods: append(many(1, "web", "1", is("web")), many(1, "log", "1", near("web", func(t *corev1.PodAffinityTerm) { t.LabelSelector = nil }))...), vms: 1, left: 1, why: "none of the pods"},
		"starts only when none is found": {pods: append(append(many(1, "a", "3", is("b"), near("b")), many(1, "b", "1", is("b"), near("c"))...), many(1, "c", "1", is("c"))...), vms: 1, left: 1, why: "no VM has room"},
		"each starts a group of its own": {pods: append(many(1, "a", "3", is("a"), near("a")), many(1, "b", "3", is("b"), near("b"))...), vms: 2},
	} {
		t.Run(name, func(t *testing.T) {
			offer := offered("4", tt.daemons...)
			places := map[*corev1.Pod][]int{}
			for _, p := range tt.pods {
				if err := offer.Shape.Judge(offer.Node, p, nil); err != nil {
					t.Fatal(err)
				}
				places[p] = []int{0}
			}
			groups, left, err := Join(tt.pods, places, []Offer{offer}, listOf(tt.on...))
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != tt.left {
				t.Errorf("%d pods left, want %d: %v", len(left), tt.left, left)
			}
			for _, why := range left {
				if !strings.Contains(why, tt.why) {
					t.Errorf("left because %q, want %q", why, tt.why)
				}
			}
			rest := slices.DeleteFunc(slices.Clone(tt.pods), func(p *corev1.Pod) bool { return left[p] != "" })
			if vms, without := Pack(offer.Node, rest, Ties{Groups: groups}, 0, 20); vms != tt.vms || without != 0 {
				t.Errorf("Pack = %d VMs, %d without; want %d", vms, without, tt.vms)
			}
		})
	}
}

// A group goes to a kind of VM that has room for all of it.
func TestJoinOffers(t *testing.T) {
	small, large := offered("2"), offered("4")
	web, log := pod("1500m", "64Mi", app("web", "default")), pod("1", "64Mi", near("web"))
	places := map[*corev1.Pod][]int{web: {0, 1}, log: {0, 1}}
	groups, left, err := Join([]*corev1.Pod{log, web}, places, []Offer{small, large}, listOf())
	if err != nil || len(left) != 0 || !slices.Equal(places[web], []int{1}) || !slices.Equal(places[log], []int{1}) {
		t.Errorf("places = %v, %v, left = %v, error = %v; want only the large one", places[web], places[log], left, err)
	}
	in, out := Split(large.Node, nil, []*corev1.Pod{log, web}, Ties{Groups: groups}, 1)
	if len(in) != 2 || len(out) != 0 {
		t.Errorf("Split = %d, %d; want both in", len(in), len(out))
	}
	if vms, without := Pack(large.Node, []*corev1.Pod{log, web}, Ties{Groups: groups}, 0, 0); vms != 0 || without != 2 {
		t.Errorf("Pack without room = %d, %d; want both without", vms, without)
	}

	places = map[*corev1.Pod][]int{web: {1}, log: {0}}
	if _, left, _ = Join([]*corev1.Pod{log, web}, places, []Offer{small, large}, listOf()); left[log] == "" {
		t.Error("two pods that need different kinds of VMs are joined")
	}
	if _, _, err = Join([]*corev1.Pod{log}, places, []Offer{small, large}, func(string, labels.Selector) ([]corev1.Pod, error) { return nil, errors.New("no") }); err == nil {
		t.Error("an error of the API is lost")
	}
}

func TestGroupsKeep(t *testing.T) {
	is := func(name string) func(*corev1.Pod) { return app(name, "default") }
	web, log, more := pod("1", "64Mi", is("web")), pod("1", "64Mi", is("log"), near("web")), pod("1", "64Mi", near("log"))
	a, b, other := pod("1", "64Mi", is("a"), near("a")), pod("1", "64Mi", is("a"), near("a")), pod("1", "64Mi")
	all := []*corev1.Pod{web, log, more, a, b, other}
	places := map[*corev1.Pod][]int{}
	for _, p := range all {
		places[p] = []int{0}
	}
	groups, left, err := Join(all, places, []Offer{offered("8")}, listOf())
	if err != nil || len(left) != 0 {
		t.Fatal(left, err)
	}
	for name, tt := range map[string]struct{ pods, placed, want []*corev1.Pod }{
		"all":                               {all, nil, all},
		"without the first of a chain":      {[]*corev1.Pod{log, more, other}, nil, []*corev1.Pod{other}},
		"without the last":                  {[]*corev1.Pod{web, log}, nil, []*corev1.Pod{web, log}},
		"the other one starts":              {[]*corev1.Pod{b}, nil, []*corev1.Pod{b}},
		"not when one has a place":          {[]*corev1.Pod{b, other}, []*corev1.Pod{a}, []*corev1.Pod{other}},
		"what it needs has a place already": {[]*corev1.Pod{log, more}, []*corev1.Pod{web}, nil},
	} {
		if kept, dropped := groups.Keep(tt.pods, tt.placed); !slices.Equal(kept, tt.want) || len(kept)+len(dropped) != len(tt.pods) {
			t.Errorf("%s: kept %d, dropped %d; want %d kept", name, len(kept), len(dropped), len(tt.want))
		}
	}
	if !groups.Allow(a, nil) || groups.Allow(log, nil) || !groups.Allow(log, []corev1.Pod{*web}) || !groups.Allow(other, nil) {
		t.Error("Allow is wrong about a node there is")
	}
}

// Whatever the pods are, the scheduler can place each group in the order that Join found.
func TestJoinLikeScheduler(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2)) // the same cases each time
	names := []string{"a", "b", "c", "d"}
	any := func() string { return names[random.IntN(len(names))] }
	grouped := 0
	for round := range 3000 {
		offer := offered("4")
		places := map[*corev1.Pod][]int{}
		var pods []*corev1.Pod
		for i := range 1 + random.IntN(8) {
			p := pod(fmt.Sprintf("%dm", 100+random.IntN(2000)), "64Mi", app(any(), "default"), named(fmt.Sprint(i)))
			if random.IntN(4) == 0 {
				own := p.Labels
				apart(any())(p)
				p.Labels = own
			}
			for range random.IntN(3) {
				near(any())(p)
			}
			pods, places[p] = append(pods, p), []int{0}
		}
		var on []corev1.Pod
		if random.IntN(3) == 0 {
			p := pod("1", "64Mi", app(any(), "default"))
			p.Spec.NodeName = "node-1"
			on = append(on, *p)
		}
		groups, left, err := Join(pods, places, []Offer{offer}, listOf(on...))
		if err != nil {
			t.Fatal(err)
		}
		meets := func(p, o *corev1.Pod) bool {
			for _, term := range affinity(p) {
				if o.Labels["app"] != term.LabelSelector.MatchLabels["app"] {
					return false
				}
			}
			return true
		}
		seen := map[*group]bool{}
		for _, p := range pods {
			m := groups[p]
			if m == nil && left[p] == "" && MustJoin(p) {
				t.Fatalf("round %d: pod %s is neither in a group nor left", round, p.Name)
			}
			if m == nil || seen[m.group] {
				continue
			}
			seen[m.group] = true
			grouped++
			var there []*corev1.Pod
			cpu := int64(0)
			for _, o := range m.group.members {
				cpu += o.pod.Spec.Containers[0].Resources.Requests.Cpu().MilliValue()
				nextTo := slices.ContainsFunc(there, func(q *corev1.Pod) bool { return meets(o.pod, q) })
				first := meets(o.pod, o.pod) && !slices.ContainsFunc(on, func(q corev1.Pod) bool { return meets(o.pod, &q) }) && len(there) == 0
				if MustJoin(o.pod) && !nextTo && !first {
					t.Fatalf("round %d: the scheduler would refuse pod %s", round, o.pod.Name)
				}
				for _, q := range there {
					if Apart(o.pod, []corev1.Pod{*q}) != nil {
						t.Fatalf("round %d: pods %s and %s can't share a node", round, o.pod.Name, q.Name)
					}
				}
				there = append(there, o.pod)
			}
			if cpu > 4000 {
				t.Fatalf("round %d: a group needs %dm CPU", round, cpu)
			}
		}
	}
	if grouped < 1000 {
		t.Errorf("only %d groups: the cases are too easy", grouped)
	}
}

func BenchmarkJoin(b *testing.B) {
	var pods []*corev1.Pod
	for i := range 2000 {
		name := fmt.Sprint(i % 200)
		pods = append(pods, pod("10m", "16Mi", app(name, "default"), near(name), named(fmt.Sprint(i))))
	}
	offer := offered("4")
	for b.Loop() {
		places := map[*corev1.Pod][]int{}
		for _, p := range pods {
			places[p] = []int{0}
		}
		groups, _, _ := Join(pods, places, []Offer{offer}, listOf())
		Pack(offer.Node, pods, Ties{Groups: groups}, 0, 2000)
	}
}
