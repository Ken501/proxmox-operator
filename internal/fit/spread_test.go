package fit

import (
	"errors"
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

func TestSpread(t *testing.T) {
	size := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourcePods: resource.MustParse("10")}
	fresh := &corev1.Node{Status: corev1.NodeStatus{Allocatable: size}}
	node := func(name string, taints ...corev1.Taint) corev1.Node {
		return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{corev1.LabelHostname: name, "pool": name[:1]}}, Spec: corev1.NodeSpec{Taints: taints}}
	}
	web := map[string]string{"app": "web"}
	running := func(node string, n int, change func(*corev1.Pod)) []corev1.Pod {
		var out []corev1.Pod
		for range n {
			p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Labels: web}, Spec: corev1.PodSpec{NodeName: node}}
			if change != nil {
				change(&p)
			}
			out = append(out, p)
		}
		return out
	}
	honor, ignore := corev1.NodeInclusionPolicyHonor, corev1.NodeInclusionPolicyIgnore
	tainted := corev1.Taint{Key: "control-plane", Effect: corev1.TaintEffectNoSchedule}
	now := metav1.Now()

	for name, tt := range map[string]struct {
		nodes   []corev1.Node
		running []corev1.Pod
		waiting int
		cpu     string
		change  func(*corev1.Pod, *corev1.TopologySpreadConstraint)
		coming  int
		want    int    // VMs
		allowed string // by the constraint alone
	}{
		// The scheduler puts all on the only node: none is ahead of another one.
		"from zero":                 {waiting: 4, want: 1},
		"from zero, too large":      {waiting: 6, cpu: "1", want: 2},
		"from zero, on its way":     {waiting: 4, coming: 1, want: 0},
		"from zero, 3 nodes wanted": {waiting: 6, want: 3, change: func(_ *corev1.Pod, c *corev1.TopologySpreadConstraint) { c.MinDomains = ptr(int32(3)) }},
		"3 nodes wanted, 2 there": {nodes: []corev1.Node{node("a1"), node("a2")}, running: append(running("a1", 1, nil), running("a2", 1, nil)...), waiting: 1, want: 1,
			change: func(_ *corev1.Pod, c *corev1.TopologySpreadConstraint) { c.MinDomains = ptr(int32(3)) }},
		"a full node without any": {nodes: []corev1.Node{node("a1"), node("a2")}, running: running("a1", 1, nil), waiting: 3, want: 3, allowed: "a2"},
		"maxSkew 2":               {nodes: []corev1.Node{node("a1"), node("a2")}, running: running("a1", 1, nil), waiting: 4, want: 2, allowed: "a1 a2", change: func(_ *corev1.Pod, c *corev1.TopologySpreadConstraint) { c.MaxSkew = 2 }},
		"as many everywhere":      {nodes: []corev1.Node{node("a1"), node("a2")}, running: append(running("a1", 2, nil), running("a2", 2, nil)...), waiting: 3, want: 1, allowed: "a1 a2"},
		"another pool's node": {nodes: []corev1.Node{node("a1"), node("b1")}, running: running("a1", 3, nil), waiting: 4, want: 1, allowed: "a1 b1", change: func(p *corev1.Pod, _ *corev1.TopologySpreadConstraint) {
			p.Spec.NodeSelector = map[string]string{"pool": "a"}
		}},
		"another pool's, all count": {nodes: []corev1.Node{node("a1"), node("b1")}, running: running("a1", 3, nil), waiting: 4, want: 4, allowed: "b1", change: func(p *corev1.Pod, c *corev1.TopologySpreadConstraint) {
			p.Spec.NodeSelector, c.NodeAffinityPolicy = map[string]string{"pool": "a"}, &ignore
		}},
		"tainted nodes count":        {nodes: []corev1.Node{node("c1", tainted)}, waiting: 2, want: 2, allowed: "c1"},
		"unless their taints matter": {nodes: []corev1.Node{node("c1", tainted)}, waiting: 2, want: 1, allowed: "c1", change: func(_ *corev1.Pod, c *corev1.TopologySpreadConstraint) { c.NodeTaintsPolicy = &honor }},
		"others and old ones don't count": {nodes: []corev1.Node{node("a1")}, waiting: 1, want: 1, allowed: "a1", running: append(append(
			running("a1", 1, func(p *corev1.Pod) { p.Labels = nil }),
			running("a1", 1, func(p *corev1.Pod) { p.DeletionTimestamp = &now })...),
			running("a1", 1, func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })...)},
		"one version": {nodes: []corev1.Node{node("a1"), node("a2")}, running: running("a1", 1, func(p *corev1.Pod) { p.Labels = map[string]string{"app": "web", "version": "1"} }), waiting: 1, want: 1, allowed: "a1 a2",
			change: func(p *corev1.Pod, c *corev1.TopologySpreadConstraint) {
				p.Labels, c.MatchLabelKeys = map[string]string{"app": "web", "version": "2"}, []string{"version", "none"}
			}},
		"counts others only": {nodes: []corev1.Node{node("a1"), node("a2")}, running: running("a1", 1, nil), waiting: 3, want: 1, allowed: "a1 a2", change: func(p *corev1.Pod, _ *corev1.TopologySpreadConstraint) { p.Labels = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			spreads := Spreads{}
			var pods []*corev1.Pod
			for i := range tt.waiting {
				cpu := tt.cpu
				if cpu == "" {
					cpu = "100m"
				}
				p := pod(cpu, "10Mi")
				p.Name, p.Namespace, p.Labels = fmt.Sprint(i), "default", web
				c := corev1.TopologySpreadConstraint{MaxSkew: 1, TopologyKey: corev1.LabelHostname, WhenUnsatisfiable: corev1.DoNotSchedule, LabelSelector: &metav1.LabelSelector{MatchLabels: web}}
				if tt.change != nil {
					tt.change(p, &c)
				}
				p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{c}
				s, err := SpreadOf(p, tt.nodes, func(namespace string, match labels.Selector) ([]corev1.Pod, error) {
					if namespace != "default" || !match.Matches(labels.Set{"app": "web", "version": "2"}) {
						t.Errorf("asked for %s in %s", match, namespace)
					}
					return tt.running, nil
				})
				if err != nil {
					t.Fatal(err)
				}
				spreads[p] = s
				pods = append(pods, p)
			}
			if vms, left := Pack(fresh, pods, Ties{Spreads: spreads}, tt.coming, 10); vms != tt.want || left != 0 {
				t.Errorf("Pack = %d VMs, %d left; want %d", vms, left, tt.want)
			}
			allowed := ""
			for i := range tt.nodes {
				if spreads.Allow(pods[0], &tt.nodes[i]) {
					allowed += " " + tt.nodes[i].Name
				}
			}
			if want := tt.allowed; allowed != "" && allowed[1:] != want || allowed == "" && want != "" {
				t.Errorf("allowed on %q, want %q", allowed, want)
			}
		})
	}

	p := pod("1", "1Gi")
	p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: corev1.LabelHostname, WhenUnsatisfiable: corev1.DoNotSchedule}}
	if _, err := SpreadOf(p, nil, func(string, labels.Selector) ([]corev1.Pod, error) { return nil, errors.New("boom") }); err == nil {
		t.Error("an error is lost")
	}
}

func ptr[T any](v T) *T { return &v }
