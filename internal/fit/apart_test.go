package fit

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// apart gives a pod the label app and keeps it off the nodes of others with the same one.
func apart(app string, change ...func(*corev1.PodAffinityTerm)) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Labels = map[string]string{"app": app}
		term := corev1.PodAffinityTerm{TopologyKey: corev1.LabelHostname, LabelSelector: &metav1.LabelSelector{MatchLabels: p.Labels}}
		for _, f := range change {
			f(&term)
		}
		if p.Spec.Affinity == nil {
			p.Spec.Affinity = &corev1.Affinity{}
		}
		p.Spec.Affinity.PodAntiAffinity = &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{term}}
	}
}

func app(name, namespace string) func(*corev1.Pod) {
	return func(p *corev1.Pod) { p.Namespace, p.Labels = namespace, map[string]string{"app": name} }
}

func TestApart(t *testing.T) {
	done := pod("1", "1Gi", app("a", "default"))
	done.Status.Phase = corev1.PodSucceeded
	in := func(namespaces ...string) func(*corev1.PodAffinityTerm) {
		return func(t *corev1.PodAffinityTerm) { t.Namespaces = namespaces }
	}
	for name, tt := range map[string]struct {
		pod, on *corev1.Pod
		apart   bool
	}{
		"no rules":                      {pod("1", "1Gi"), pod("1", "1Gi"), false},
		"its own rule":                  {pod("1", "1Gi", apart("a")), pod("1", "1Gi", app("a", "default")), true},
		"the other's rule":              {pod("1", "1Gi", app("a", "default")), pod("1", "1Gi", apart("a")), true},
		"another app":                   {pod("1", "1Gi", apart("a")), pod("1", "1Gi", apart("b")), false},
		"another namespace":             {pod("1", "1Gi", apart("a")), pod("1", "1Gi", app("a", "other")), false},
		"that namespace":                {pod("1", "1Gi", apart("a", in("other"))), pod("1", "1Gi", app("a", "other")), true},
		"only that namespace":           {pod("1", "1Gi", apart("a", in("other"))), pod("1", "1Gi", app("a", "default")), false},
		"all namespaces":                {pod("1", "1Gi", apart("a", func(t *corev1.PodAffinityTerm) { t.NamespaceSelector = &metav1.LabelSelector{} })), pod("1", "1Gi", app("a", "other")), true},
		"no selector matches nothing":   {pod("1", "1Gi", apart("a", func(t *corev1.PodAffinityTerm) { t.LabelSelector = nil })), pod("1", "1Gi", app("a", "default")), false},
		"an empty one matches any pod":  {pod("1", "1Gi", apart("a", func(t *corev1.PodAffinityTerm) { t.LabelSelector = &metav1.LabelSelector{} })), pod("1", "1Gi"), true},
		"a finished pod":                {pod("1", "1Gi", apart("a")), done, false},
		"the other's rule about a zone": {pod("1", "1Gi", app("a", "default")), pod("1", "1Gi", apart("a", func(t *corev1.PodAffinityTerm) { t.TopologyKey = corev1.LabelTopologyZone })), false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Apart(tt.pod, []corev1.Pod{*pod("1", "1Gi"), *tt.on}); (got != nil) != tt.apart {
				t.Errorf("Apart = %v, want one: %t", got, tt.apart)
			}
		})
	}
}

func TestRulesNotJudged(t *testing.T) {
	for name, change := range map[string]func(*corev1.PodAffinityTerm){
		"zone": func(t *corev1.PodAffinityTerm) { t.TopologyKey = corev1.LabelTopologyZone },
		"selected": func(t *corev1.PodAffinityTerm) {
			t.NamespaceSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"team": "a"}}
		},
		"invalid": func(t *corev1.PodAffinityTerm) {
			t.LabelSelector = &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "a", Operator: "Is"}}}
		},
	} {
		if shape().Judge(shape().Node(), pod("1", "1Gi", apart("a", change)), nil) == nil {
			t.Errorf("%s: the pod is accepted", name)
		}
	}
}

func TestPackApart(t *testing.T) {
	node := &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourcePods: resource.MustParse("10"),
	}}}
	many := func(n int, name string, change func(*corev1.Pod)) []*corev1.Pod {
		var pods []*corev1.Pod
		for i := range n {
			pods = append(pods, pod("100m", "64Mi", change, func(p *corev1.Pod) { p.Name = fmt.Sprintf("%s-%d", name, i) }))
		}
		return pods
	}
	both := append(many(3, "a", apart("a")), many(3, "b", apart("b"))...)
	mixed := append(many(2, "a", apart("a")), many(2, "plain", app("a", "default"))...)
	for name, tt := range map[string]struct {
		pods         []*corev1.Pod
		coming, most int
		vms, left    int
	}{
		"a VM for each":                    {pods: many(3, "a", apart("a")), most: 5, vms: 3},
		"two applications share the VMs":   {pods: both, most: 9, vms: 3},
		"coming ones count":                {pods: many(3, "a", apart("a")), coming: 2, most: 5, vms: 1},
		"limits":                           {pods: many(3, "a", apart("a")), most: 2, vms: 2, left: 1},
		"pods without a rule keep off too": {pods: mixed, most: 9, vms: 3},
		"others fill the gaps":             {pods: append(many(2, "a", apart("a")), many(5, "c", app("c", "default"))...), most: 9, vms: 2},
	} {
		if vms, left := Pack(node, tt.pods, Ties{}, tt.coming, tt.most); vms != tt.vms || left != tt.left {
			t.Errorf("%s: Pack = %d VMs, %d left; want %d, %d", name, vms, left, tt.vms, tt.left)
		}
	}
	first := many(1, "first", apart("a"))
	if in, out := Split(node, first, many(1, "a", app("a", "default")), Ties{}, 1); len(in) != 0 || len(out) != 1 {
		t.Errorf("Split puts a pod on the VM of one that excludes it: in = %v", in)
	}
}

func BenchmarkPackApart(b *testing.B) {
	node := shape().Node()
	var pods []*corev1.Pod
	for i := range 2000 {
		pods = append(pods, pod("10m", "16Mi", apart(fmt.Sprint(i%20)), func(p *corev1.Pod) { p.Name = fmt.Sprint(i) }))
	}
	for b.Loop() {
		Pack(node, pods, Ties{}, 0, 2000)
	}
}
