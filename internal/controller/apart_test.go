package controller

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// alone lets a small pod exclude the others with its label.
func alone(p *corev1.Pod) {
	p.Labels = map[string]string{"app": "alone"}
	p.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")}
	p.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
		TopologyKey: corev1.LabelHostname, LabelSelector: &metav1.LabelSelector{MatchLabels: p.Labels},
	}}}}
}

// waiting makes the scheduler say that it has no place for a pod.
func waiting(t *testing.T, name string, mutate func(*corev1.Pod)) *corev1.Pod {
	t.Helper()
	pod := podOn(t, "", name, mutate)
	pod.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Minute)),
	}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	return pod
}

// Replicas that must not share a node get a VM each, although the first node has room.
func TestDemandApart(t *testing.T) {
	const name = "demand-apart"
	_, r := demandSetup(t, name, nil)
	now := time.Now()
	r.Now = func() time.Time { return now }
	check := func(when string, want int32) {
		t.Helper()
		for range 4 {
			mustReconcile(t, r, name)
		}
		if n, c := scaling(t, name); n != want {
			t.Fatalf("%s: desiredReplicas = %d, want %d; condition = %+v", when, n, want, c)
		}
	}
	first := nodeOf(t, name, 0).Name
	podOn(t, first, name+"-running", alone)
	a, b := waiting(t, name+"-a", alone), waiting(t, name+"-b", alone)
	check("two replicas wait", 3)
	now = now.Add(4 * time.Minute)
	check("the VMs start", 3)
	joinNodes(t, name, time.Hour)
	removeNow(t, a, b)
	// The node of the first replica has room, but its rule keeps a pod without rules off too.
	plain := waiting(t, name+"-plain", func(p *corev1.Pod) {
		alone(p)
		p.Spec.Affinity = nil
	})
	check("the new nodes are empty", 3)
	for i, e := range getNodePool(t, name).Status.VMs {
		if e.Name != first {
			podOn(t, e.Name, name+"-later-"+string(rune('0'+i)), alone)
		}
	}
	now = now.Add(10 * time.Minute)
	check("every node excludes the pod", 4)
	removeNow(t, plain)
}
