package controller

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func ofApp(app string) func(*corev1.Pod) {
	return func(p *corev1.Pod) { p.Labels = map[string]string{"app": app} }
}

func each(change ...func(*corev1.Pod)) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		for _, f := range change {
			f(p)
		}
	}
}

// nextTo makes a pod run on a node with a pod that has the given label app.
func nextTo(app string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Affinity = &corev1.Affinity{PodAffinity: &corev1.PodAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
			TopologyKey: corev1.LabelHostname, LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}},
		}}}}
	}
}

// Pods that must run next to others get a VM together with them, and none when a VM of their own
// wouldn't help.
func TestDemandJoin(t *testing.T) {
	const name = "demand-join"
	_, r := demandSetup(t, name, nil)
	now := time.Now()
	r.Now = func() time.Time { return now }
	check := func(when string, want int32, says string) {
		t.Helper()
		for range 4 {
			mustReconcile(t, r, name)
		}
		if n, c := scaling(t, name); n != want || !strings.Contains(c.Message, says) {
			t.Fatalf("%s: desiredReplicas = %d, want %d and %q; condition = %+v", when, n, want, says, c)
		}
	}
	on := func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{nodePoolLabel: name} }
	first := nodeOf(t, name, 0)
	podOn(t, first.Name, name+"-large", requesting("1900m"))

	alone := waiting(t, name+"-alone", each(requesting("100m"), on, nextTo(name+"-web")))
	check("what it needs is nowhere", 1, "none of the pods it must run next to")
	web := waiting(t, name+"-web", each(requesting("1"), on, ofApp(name+"-web")))
	check("that waits too", 2, "2 pending pod(s)")

	// Its node arrives, and the scheduler has only placed the one without a rule yet.
	now = now.Add(2 * time.Minute)
	joinNodes(t, name, -time.Until(now))
	np := getNodePool(t, name)
	second := np.Status.VMs[0].Name // they are sorted by their random names
	if second == first.Name {
		second = np.Status.VMs[1].Name
	}
	removeNow(t, web)
	podOn(t, second, name+"-web-runs", each(requesting("1"), ofApp(name+"-web")))
	check("the other one has just got its node", 2, "on other nodes")
	now = now.Add(2 * time.Minute)
	check("and still waits", 2, "on other nodes")
	removeNow(t, alone)

	// Its own kind: together on one VM, as many as it holds.
	kind := ofApp(name + "-own")
	var own []*corev1.Pod
	for _, n := range []string{"-a", "-b", "-c"} {
		own = append(own, waiting(t, name+n, each(requesting("900m"), on, kind, nextTo(name+"-own"))))
	}
	podOn(t, second, name+"-more", requesting("900m"))
	check("two of three fit on a VM", 3, "no VM has room for it together")
	removeNow(t, own...)
}

// All pods of a group go to the pool whose VMs have room for the group, also when each of them
// would fit on a smaller one.
func TestDemandJoinPool(t *testing.T) {
	const small, large = "join-small", "join-large"
	pve, r := demandSetup(t, small, nil)
	scalingPool(t, pve, large, func(s *v1alpha1.VMNodePoolSpec) { s.VM.Cores = 4 })
	for range 4 {
		mustReconcile(t, r, large)
	}
	joinNodes(t, large, time.Hour)
	for _, n := range []string{small, large} {
		podOn(t, nodeOf(t, n, 0).Name, n+"-full", requesting("1900m"))
	}
	podOn(t, nodeOf(t, large, 0).Name, large+"-more", requesting("1900m"))
	var pods []*corev1.Pod
	for _, n := range []string{"-a", "-b"} {
		pods = append(pods, waiting(t, small+n, each(requesting("1500m"), ofApp(small), nextTo(small))))
	}
	for range 4 {
		mustReconcile(t, r, small)
		mustReconcile(t, r, large)
	}
	if n, c := scaling(t, small); n != 1 {
		t.Errorf("the small pool wants %d VMs, want 1: %+v", n, c)
	}
	if n, c := scaling(t, large); n != 2 {
		t.Errorf("the large pool wants %d VMs, want 2: %+v", n, c)
	}
	removeNow(t, pods...)
}
