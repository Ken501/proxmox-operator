package fit

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func moving(name, cpu, memory string, change func(*corev1.Pod)) *corev1.Pod {
	yes := true
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: name, OwnerReferences: []metav1.OwnerReference{{Kind: "ReplicaSet", Name: "r", Controller: &yes}}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory)}}}}},
	}
	if change != nil {
		change(pod)
	}
	return pod
}

func place(name, cpu, memory string, pods ...corev1.Pod) Target {
	return Target{Pods: pods, Free: &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"zone": name}},
		Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory), corev1.ResourcePods: resource.MustParse("10")}},
	}}
}

func TestMove(t *testing.T) {
	apart := func(p *corev1.Pod) {
		p.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{TopologyKey: corev1.LabelHostname}}}}
	}
	volume := func(s corev1.VolumeSource) func(*corev1.Pod) {
		return func(p *corev1.Pod) { p.Spec.Volumes = []corev1.Volume{{Name: "v", VolumeSource: s}} }
	}
	tainted, cordoned, full := place("x", "4", "8Gi"), place("x", "4", "8Gi"), place("x", "4", "8Gi")
	tainted.Free.Spec.Taints = []corev1.Taint{{Key: "k", Effect: corev1.TaintEffectNoSchedule}}
	cordoned.Free.Spec.Unschedulable = true
	full.Free.Status.Allocatable[corev1.ResourcePods] = resource.MustParse("0")
	tied := func(*corev1.Pod, *corev1.Volume) (Volume, error) {
		return Volume{Nodes: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "zone", Operator: corev1.NodeSelectorOpIn, Values: []string{"old"}}},
		}}}}, nil
	}
	one := moving("p", "1", "1Gi", nil)
	for _, tt := range []struct {
		name    string
		pods    []*corev1.Pod
		targets []Target
		want    string // "" when they can move
	}{
		{"nothing to move", nil, nil, ""},
		{"no other node", []*corev1.Pod{one}, nil, "no room"},
		{"fits", []*corev1.Pod{one}, []Target{place("x", "1", "1Gi")}, ""},
		{"each fits, but not both", []*corev1.Pod{one, moving("q", "1", "1Gi", nil)}, []Target{place("x", "1500m", "4Gi")}, "no room"},
		{"over two nodes", []*corev1.Pod{one, moving("q", "1", "1Gi", nil)}, []Target{place("x", "1", "1Gi"), place("y", "1", "1Gi")}, ""},
		{"the large one first", []*corev1.Pod{moving("s", "1", "1Gi", nil), moving("l", "2", "3Gi", nil)}, []Target{place("x", "2", "3Gi"), place("y", "1", "1Gi")}, ""},
		{"node full of pods", []*corev1.Pod{one}, []Target{full}, "no room"},
		{"taint", []*corev1.Pod{one}, []Target{tainted}, "no room"},
		{"cordoned", []*corev1.Pod{one}, []Target{cordoned}, "no room"},
		{"selector of another node", []*corev1.Pod{moving("p", "1", "1Gi", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{"zone": "y"} })}, []Target{place("x", "4", "8Gi")}, "no room"},
		{"a pod there keeps others off", []*corev1.Pod{one}, []Target{place("x", "4", "8Gi", *moving("o", "1", "1Gi", apart))}, "no room"},
		{"anti-affinity", []*corev1.Pod{moving("p", "1", "1Gi", apart)}, []Target{place("x", "4", "8Gi")}, "anti-affinity"},
		{"affinity", []*corev1.Pod{moving("p", "1", "1Gi", near("web"))}, []Target{place("x", "4", "8Gi")}, "required pod affinity"},
		{"spread", []*corev1.Pod{moving("p", "1", "1Gi", func(p *corev1.Pod) {
			p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{TopologyKey: corev1.LabelHostname, WhenUnsatisfiable: corev1.DoNotSchedule}}
		})}, []Target{place("x", "4", "8Gi")}, "topology spread"},
		{"no controller", []*corev1.Pod{moving("p", "1", "1Gi", func(p *corev1.Pod) { p.OwnerReferences = nil })}, []Target{place("x", "4", "8Gi")}, "create it again"},
		{"Job", []*corev1.Pod{moving("p", "1", "1Gi", func(p *corev1.Pod) { p.OwnerReferences[0].Kind = "Job" })}, []Target{place("x", "4", "8Gi")}, "start over"},
		{"no requests", []*corev1.Pod{moving("p", "0", "0", nil)}, []Target{place("x", "0", "0")}, ""},
		{"volume tied to its node", []*corev1.Pod{moving("p", "1", "1Gi", volume(corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "c"}}))}, []Target{place("x", "4", "8Gi")}, "no room"},
		{"emptyDir", []*corev1.Pod{moving("p", "1", "1Gi", volume(corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}))}, []Target{place("x", "4", "8Gi")}, "disruption.deleteEmptyDirData allows"},
		{"emptyDir and hostPath", []*corev1.Pod{moving("p", "1", "1Gi", func(p *corev1.Pod) {
			p.Spec.Volumes = []corev1.Volume{{Name: "a", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}, {Name: "b", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/d"}}}}
		})}, []Target{place("x", "4", "8Gi")}, "volume b is on the node"},
		{"ephemeral volume", []*corev1.Pod{moving("p", "1", "1Gi", volume(corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}}))}, []Target{place("x", "4", "8Gi")}, "would be deleted"},
		{"hostPath", []*corev1.Pod{moving("p", "1", "1Gi", volume(corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/d"}}))}, []Target{place("x", "4", "8Gi")}, "is on the node"},
	} {
		// Twice: the first time must leave the targets as they were.
		for range 2 {
			err := Move(tt.pods, tt.targets, tied, false)
			if (err == nil) != (tt.want == "") || (err != nil && !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("%s: %v, want %q", tt.name, err, tt.want)
			}
		}
	}
	scratch := moving("p", "1", "1Gi", volume(corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}))
	if err := Move([]*corev1.Pod{scratch}, []Target{place("x", "4", "8Gi")}, nil, true); err != nil {
		t.Errorf("emptyDir allowed: %v", err)
	}
}
