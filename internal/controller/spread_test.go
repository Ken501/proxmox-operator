package controller

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Pods that must be spread get as many VMs as the scheduler needs, and no more while their
// nodes arrive.
func TestDemandSpread(t *testing.T) {
	const name = "demand-spread"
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
	spread := func(p *corev1.Pod) {
		p.Labels = map[string]string{"app": name}
		requesting("100m")(p)
		p.Spec.NodeSelector = map[string]string{nodePoolLabel: name}
		p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{
			MaxSkew: 1, TopologyKey: corev1.LabelHostname, WhenUnsatisfiable: corev1.DoNotSchedule, LabelSelector: &metav1.LabelSelector{MatchLabels: p.Labels},
		}}
	}
	// Another node of the cluster that the pods don't select.
	createForTest(t, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name + "-other", Labels: map[string]string{corev1.LabelHostname: name + "-other"}}})

	first := nodeOf(t, name, 0)
	podOn(t, first.Name, name+"-large", requesting("2"))
	podOn(t, first.Name, name+"-running", spread)
	a, b := waiting(t, name+"-a", spread), waiting(t, name+"-b", spread)
	check("two wait, one VM takes both", 2)
	now = now.Add(4 * time.Minute)
	joinNodes(t, name, -time.Until(now)) // Ready just now
	check("its node has just joined, without pods", 2)
	now = now.Add(4 * time.Minute)
	check("it has room, so another one wouldn't help", 2)
	removeNow(t, a, b)
}
