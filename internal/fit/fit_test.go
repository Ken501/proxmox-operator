package fit

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func pod(cpu, memory string, change ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "p"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory),
		}}}}},
	}
	for _, f := range change {
		f(p)
	}
	return p
}

func shape(change ...func(*Shape)) Shape {
	s := Shape{Cores: 4, Memory: resource.MustParse("8Gi"), Labels: map[string]string{"pool": "a"}, PerVM: []string{"example.com/host"}}
	for _, f := range change {
		f(&s)
	}
	return s
}

func requireNode(op corev1.NodeSelectorOperator, key string, values ...string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
			NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: key, Operator: op, Values: values}}}},
		}}}
	}
}

func claim(p *corev1.Pod) {
	p.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}}}}
}

func TestJudge(t *testing.T) {
	tainted := func(s *Shape) {
		s.Taints = []corev1.Taint{{Key: "only", Value: "batch", Effect: corev1.TaintEffectNoSchedule}}
	}
	term := []corev1.PodAffinityTerm{{TopologyKey: corev1.LabelHostname}}
	on := func(key, value string) Volume {
		return Volume{Name: "PersistentVolume x", Nodes: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{
			{Key: key, Operator: corev1.NodeSelectorOpIn, Values: []string{value}},
		}}}}}
	}
	scratch := func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "scratch", VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}}}
	}
	for name, tt := range map[string]struct {
		shape     Shape
		pod       *corev1.Pod
		volume    Volume
		volumeErr error
		want      string // part of the reason; "" when it fits
	}{
		"fits":              {shape: shape(), pod: pod("1", "1Gi")},
		"too much CPU":      {shape: shape(), pod: pod("5", "1Gi"), want: "requests 5 cpu"},
		"too much memory":   {shape: shape(), pod: pod("1", "8Gi"), want: "requests 8Gi memory"},
		"beyond any number": {shape: shape(), pod: pod("9000000000000000000", "1Gi"), want: "cpu"},
		"unknown resource": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			p.Spec.Containers[0].Resources.Requests["example.com/gpu"] = resource.MustParse("1")
		}), want: "example.com/gpu"},
		"init container counts": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			p.Spec.InitContainers = pod("6", "1Gi").Spec.Containers
		}), want: "requests 6 cpu"},

		"selector matches":     {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"pool": "a"} })},
		"selector of Linux":    {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{corev1.LabelOSStable: "linux"} })},
		"selector of others":   {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"pool": "b"} }), want: "doesn't match the pool's labels"},
		"affinity matches":     {shape: shape(), pod: pod("1", "1Gi", requireNode(corev1.NodeSelectorOpIn, "pool", "a", "b"))},
		"affinity of others":   {shape: shape(), pod: pod("1", "1Gi", requireNode(corev1.NodeSelectorOpNotIn, "pool", "a")), want: "doesn't match the pool's labels"},
		"selector of one node": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{corev1.LabelHostname: "x"} }), want: "isn't known before a VM exists"},
		"affinity to one host": {shape: shape(), pod: pod("1", "1Gi", requireNode(corev1.NodeSelectorOpNotIn, "example.com/host", "x")), want: "example.com/host"},
		"affinity to node name": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			requireNode(corev1.NodeSelectorOpExists, "pool")(p)
			terms := p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
			terms[0] = corev1.NodeSelectorTerm{MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpNotIn, Values: []string{"x"}}}}
		}), want: "isn't known before a VM exists"},

		"taint not tolerated": {shape: shape(tainted), pod: pod("1", "1Gi"), want: "only=batch:NoSchedule"},
		"taint tolerated": {shape: shape(tainted), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			p.Spec.Tolerations = []corev1.Toleration{{Key: "only", Operator: corev1.TolerationOpExists}}
		})},
		"soft taint": {shape: shape(func(s *Shape) { s.Taints = []corev1.Taint{{Key: "x", Effect: corev1.TaintEffectPreferNoSchedule}} }), pod: pod("1", "1Gi")},

		"pod affinity over nodes": {shape: shape(), pod: pod("1", "1Gi", near("web"))},
		"pod affinity over zones": {shape: shape(), pod: pod("1", "1Gi", near("web", func(t *corev1.PodAffinityTerm) { t.TopologyKey = corev1.LabelTopologyZone })), want: "pod affinity is only supported over"},
		"pod affinity and spread": {shape: shape(), pod: pod("1", "1Gi", near("web"), func(p *corev1.Pod) {
			p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{MaxSkew: 1, TopologyKey: corev1.LabelHostname, WhenUnsatisfiable: corev1.DoNotSchedule}}
		}), want: "together with a topology spread"},
		"apart by host": {shape: shape(), pod: pod("1", "1Gi", apart("a"))},
		"apart from a DaemonSet": {shape: shape(func(s *Shape) {
			ds := appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "agent"}}
			ds.Spec.Template.Labels = map[string]string{"app": "a"}
			s.DaemonSets = []appsv1.DaemonSet{ds}
		}), pod: pod("1", "1Gi", apart("a")), want: "DaemonSet default/agent"},
		"pod anti-affinity by zone": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			term := []corev1.PodAffinityTerm{{TopologyKey: corev1.LabelTopologyZone}}
			p.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: term}}
		}), want: "pod anti-affinity"},
		"preferred anti-affinity": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			p.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{Weight: 1, PodAffinityTerm: term[0]}}}}
		})},
		"hard spread": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{TopologyKey: corev1.LabelHostname, WhenUnsatisfiable: corev1.DoNotSchedule}}
		})},
		"hard spread over zones": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{TopologyKey: "zone", WhenUnsatisfiable: corev1.DoNotSchedule}}
		}), want: "only supported over kubernetes.io/hostname, not zone"},
		"soft spread": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) {
			p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{WhenUnsatisfiable: corev1.ScheduleAnyway}}
		})},
		"host port":      {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) { p.Spec.Containers[0].Ports = []corev1.ContainerPort{{HostPort: 80}} }), want: "host ports"},
		"device":         {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) { p.Spec.ResourceClaims = []corev1.PodResourceClaim{{Name: "x"}} }), want: "resource claims"},
		"makes room now": {shape: shape(), pod: pod("1", "1Gi", func(p *corev1.Pod) { p.Status.NominatedNodeName = "node-1" }), want: "about to run on node node-1"},

		"volume for all nodes": {shape: shape(), pod: pod("1", "1Gi", claim)},
		"volume of one node":   {shape: shape(), pod: pod("1", "1Gi", claim), volume: on(corev1.LabelHostname, "node-1"), want: "PersistentVolume x is tied to other nodes"},
		"volume of the pool":   {shape: shape(), pod: pod("1", "1Gi", claim), volume: on("pool", "a")},
		"ephemeral volume":     {shape: shape(), pod: pod("1", "1Gi", scratch)},
		"ephemeral elsewhere":  {shape: shape(), pod: pod("1", "1Gi", scratch), volume: on("zone", "b"), want: "tied to other nodes"},
		"claim unreadable":     {shape: shape(), pod: pod("1", "1Gi", claim), volumeErr: errors.New("boom"), want: "boom"},
	} {
		t.Run(name, func(t *testing.T) {
			volumes := func(*corev1.Pod, *corev1.Volume) (Volume, error) { return tt.volume, tt.volumeErr }
			err := tt.shape.Judge(tt.shape.Node(), tt.pod, volumes)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("Judge = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestNode(t *testing.T) {
	amount := func(n *corev1.Node, name corev1.ResourceName) int64 { return amounts(n.Status.Allocatable)[name] }

	// Estimated: less than the VM has, and nothing about a disk of unknown size.
	n := shape().Node()
	if got := amount(n, corev1.ResourceMemory); got >= 8<<30 || got < 6<<30 {
		t.Errorf("estimated memory = %d", got)
	}
	if _, ok := n.Status.Allocatable[corev1.ResourceEphemeralStorage]; ok {
		t.Error("the size of an unknown disk was made up")
	}

	// Nodes that have joined showed what is really there.
	offer := corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("3500m"), corev1.ResourceMemory: resource.MustParse("7Gi"), corev1.ResourcePods: resource.MustParse("50"),
	}
	ds := func(name, cpu string, change ...func(*corev1.Pod)) appsv1.DaemonSet {
		return appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{Spec: pod(cpu, "128Mi", change...).Spec}}}
	}
	s := shape(func(s *Shape) {
		s.Offer = offer
		s.DaemonSets = []appsv1.DaemonSet{
			ds("everywhere", "500m"),
			ds("elsewhere", "1", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"pool": "b"} }),
		}
	})
	n = s.Node()
	if cpu, pods := amount(n, corev1.ResourceCPU), amount(n, corev1.ResourcePods); cpu != 3000 || pods != 49 {
		t.Errorf("CPU = %d, pods = %d, want 3000 and 49 after one DaemonSet", cpu, pods)
	}
	if l := n.Labels; l["pool"] != "a" || l[corev1.LabelHostname] != "" {
		t.Errorf("labels = %v", l)
	}
	if len(n.Spec.Taints) != 0 {
		t.Errorf("taints = %v", n.Spec.Taints)
	}
	if got := offer.Cpu().String(); got != "3500m" {
		t.Errorf("the offer was changed: %s", got)
	}
}

func TestPack(t *testing.T) {
	node := &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourcePods: resource.MustParse("10"),
	}}}
	many := func(n int, cpu, memory string) []*corev1.Pod {
		var pods []*corev1.Pod
		for i := range n {
			pods = append(pods, pod(cpu, memory, func(p *corev1.Pod) { p.Name = fmt.Sprintf("p-%s-%d", cpu, i) }))
		}
		return pods
	}
	for name, tt := range map[string]struct {
		pods         []*corev1.Pod
		coming, most int
		vms, left    int
	}{
		"nothing to do":              {most: 5},
		"one pod":                    {pods: many(1, "1", "1Gi"), most: 5, vms: 1},
		"four share a VM":            {pods: many(4, "1", "1Gi"), most: 5, vms: 1},
		"five don't":                 {pods: many(5, "1", "1Gi"), most: 5, vms: 2},
		"memory decides":             {pods: many(3, "100m", "4Gi"), most: 5, vms: 2},
		"the number of pods decides": {pods: many(11, "1m", "1Mi"), most: 5, vms: 2},
		"small ones fill the gaps":   {pods: append(many(4, "1", "1Gi"), many(4, "3", "1Gi")...), most: 9, vms: 4},
		"a coming VM is enough":      {pods: many(4, "1", "1Gi"), coming: 1, most: 5},
		"a coming VM isn't enough":   {pods: many(5, "1", "1Gi"), coming: 1, most: 5, vms: 1},
		"more coming than needed":    {pods: many(1, "1", "1Gi"), coming: 3, most: 5},
		"no more than allowed":       {pods: many(9, "4", "1Gi"), most: 2, vms: 2, left: 7},
		"none allowed":               {pods: many(2, "1", "1Gi"), left: 2},
		"none allowed, one coming":   {pods: many(5, "1", "1Gi"), coming: 1, left: 1},
		"too large for any VM":       {pods: many(1, "5", "1Gi"), most: 5, left: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if vms, left := Pack(node, tt.pods, Ties{}, tt.coming, tt.most); vms != tt.vms || left != tt.left {
				t.Errorf("Pack = %d VMs, %d left; want %d, %d", vms, left, tt.vms, tt.left)
			}
		})
	}
}

func TestSplit(t *testing.T) {
	node := &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourcePods: resource.MustParse("10"),
	}}}
	var pods []*corev1.Pod
	for i, cpu := range []string{"1", "3", "2", "3"} {
		pods = append(pods, pod(cpu, "1Gi", func(p *corev1.Pod) { p.Name = fmt.Sprint(i) }))
	}
	for coming, want := range []string{" 0 1 2 3", "0 1 2 3", "0 1 3 2", "0 1 2 3 "} {
		in, out := Split(node, nil, pods, Ties{}, coming)
		var got []string
		for _, p := range in {
			got = append(got, p.Name)
		}
		in2 := strings.Join(got, " ")
		got = nil
		for _, p := range out {
			got = append(got, p.Name)
		}
		slices.Sort(got)
		if s := in2 + " " + strings.Join(got, " "); s != want {
			t.Errorf("with %d VM(s): %q, want %q", coming, s, want)
		}
	}
}

// A pod that must have its place gets it, also when a larger one or an earlier name wants it.
func TestSplitFirst(t *testing.T) {
	node := &corev1.Node{Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi"), corev1.ResourcePods: resource.MustParse("10")}}}
	first, large, small := pod("2", "1Gi"), pod("3", "1Gi"), pod("1", "1Gi")
	in, out := Split(node, []*corev1.Pod{first}, []*corev1.Pod{large, small}, Ties{}, 1)
	if len(in) != 1 || in[0] != small || len(out) != 1 || out[0] != large {
		t.Errorf("in = %v, out = %v; want the small one in and the large one out", in, out)
	}
}

func BenchmarkPack(b *testing.B) {
	s := shape()
	node := s.Node()
	var pods []*corev1.Pod
	for i := range 5000 {
		pods = append(pods, pod(fmt.Sprintf("%dm", 100+i%900), "256Mi", func(p *corev1.Pod) { p.Name = fmt.Sprint(i) }))
	}
	for b.Loop() {
		Pack(node, pods, Ties{}, 0, 5000)
	}
}
