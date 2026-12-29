package controller

import (
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// startAsked is a node pool that keeps its outdated VMs, and all of them are outdated.
func startAsked(t *testing.T, name string, n int32, mutate func(*v1alpha1.VMNodePoolSpec)) *replacing {
	t.Helper()
	s := startReplacing(t, name, n, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.Disruption.Outdated = v1alpha1.OutdatedKeep
		if mutate != nil {
			mutate(spec)
		}
	})
	s.change()
	s.passes(3)
	if s.left() != s.n || s.says() != "" {
		t.Fatalf("%d of the first VMs left, condition %q; want nothing to happen", s.left(), s.says())
	}
	return s
}

func (s *replacing) ask(value string) {
	s.t.Helper()
	np := getNodePool(s.t, s.name)
	if np.Annotations == nil {
		np.Annotations = map[string]string{}
	}
	np.Annotations[v1alpha1.ReplaceAnnotation] = value
	if value == "" {
		delete(np.Annotations, v1alpha1.ReplaceAnnotation)
	}
	update(s.t, &np)
}

func (s *replacing) asked() string {
	return getNodePool(s.t, s.name).Annotations[v1alpha1.ReplaceAnnotation]
}

func (s *replacing) node(name string) *corev1.Node {
	s.t.Helper()
	var node corev1.Node
	if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: name}, &node); err != nil {
		s.t.Fatal(err)
	}
	return &node
}

func (s *replacing) has(name string) bool {
	return slices.ContainsFunc(getNodePool(s.t, s.name).Status.VMs, func(e v1alpha1.VMStatus) bool { return e.Name == name })
}

// quiet reports whether nothing is left of a replacement.
func (s *replacing) quiet() bool {
	np := getNodePool(s.t, s.name)
	return s.asked() == "" && s.says() == "" && len(np.Status.VMs) == s.n && np.Status.ExtraVMs == 0 && s.usable() == s.n && avoidedNodes(s.t, s.name) == 0
}

// Only the named VMs are replaced, one after the other, although all are outdated.
func TestReplaceRequested(t *testing.T) {
	s := startAsked(t, "ask", 4, nil)
	for i, e := range getNodePool(t, s.name).Status.VMs {
		podOn(t, e.Name, s.name+"-"+string(rune('a'+i)), owned("500m", nil))
	}
	s.ask(s.first[2] + ", " + s.first[0])
	s.pass()
	if !strings.Contains(s.says(), "2 VM(s) to replace left; creating a new one") || avoidedNodes(t, s.name) != 2 {
		t.Errorf("says %q, %d nodes avoided, want 2", s.says(), avoidedNodes(t, s.name))
	}
	s.until("one is gone", func() bool { return s.left() == 3 })
	s.pass()
	if got := s.asked(); got != s.first[2] && got != s.first[0] {
		t.Errorf("the annotation is %q, want the one that is left", got)
	}
	s.until("replaced", s.quiet)
	s.passes(10)
	if s.has(s.first[0]) || s.has(s.first[2]) || !s.has(s.first[1]) || !s.has(s.first[3]) || !s.quiet() {
		t.Errorf("VMs %+v, want only the first and third replaced", getNodePool(t, s.name).Status.VMs)
	}
	if s.most != 5 || s.fewest < 4 {
		t.Errorf("at most %d VMs, at least %d usable, want 5 and 4", s.most, s.fewest)
	}
	if n := getNodePool(t, s.name).Status.OutdatedVMs; n != 2 {
		t.Errorf("%d VMs are outdated, want the 2 old ones", n)
	}
}

// The new VM has the same name, and isn't replaced as well.
func TestReplaceRequestedFixedName(t *testing.T) {
	s := startAsked(t, "ask-fixed", 2, func(spec *v1alpha1.VMNodePoolSpec) { spec.VMNames = []string{"ask-one", "ask-two"} })
	clones := s.pve.count("CloneVM")
	if clones != 2 {
		t.Fatalf("%d clones, want 2", clones)
	}
	s.ask("ask-two")
	s.until("replaced", func() bool { return s.pve.count("CloneVM") > clones && s.quiet() })
	s.passes(20)
	if got := s.pve.count("CloneVM") - clones; got != 1 || !s.has("ask-one") || !s.has("ask-two") || s.most != 2 || !s.quiet() {
		t.Errorf("%d new VMs, at most %d at a time, %+v; want 1 new one with the old name", got, s.most, getNodePool(t, s.name).Status.VMs)
	}
}

// Budgets hold back what the operator does by itself, not what somebody asks for.
func TestReplaceRequestedBudgets(t *testing.T) {
	s := startReplacing(t, "ask-budget", 3, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0"}}
	})
	s.change()
	s.passes(4)
	if s.left() != 3 || !strings.Contains(s.says(), "disruption.budgets keep them") {
		t.Fatalf("%d left, says %q", s.left(), s.says())
	}
	s.ask(s.first[1])
	s.until("replaced", func() bool { return !s.has(s.first[1]) && s.usable() == 3 })
	s.passes(20)
	if s.left() != 2 || !strings.Contains(s.says(), "2 VM(s) to replace stay for now: disruption.budgets keep them") || cordonedNodes(t, s.name) != 0 {
		t.Errorf("%d left, says %q, %d cordoned; want the 2 others to stay", s.left(), s.says(), cordonedNodes(t, s.name))
	}
}

// Taking the annotation away stops it, and a node that was cordoned before stays so.
func TestReplaceRequestedTakenBack(t *testing.T) {
	for _, cordoned := range []bool{false, true} {
		name := map[bool]string{false: "ask-back", true: "ask-back-cordoned"}[cordoned]
		t.Run(name, func(t *testing.T) {
			s := startReplacing(t, name, 2, func(spec *v1alpha1.VMNodePoolSpec) { spec.Disruption.Outdated = v1alpha1.OutdatedKeep })
			node := s.node(s.first[0])
			if cordoned {
				node.Spec.Unschedulable = true
				update(t, node)
			}
			podOn(t, s.first[0], "stays-"+name, owned("100m", nil)) // stopPods doesn't end it
			s.ask(s.first[0])
			s.moving()
			s.passes(2)
			if !s.has(s.first[0]) {
				t.Fatal("the VM is gone, with a pod on its node")
			}
			if n := getNodePool(t, name).Status.OutdatedVMs; n != 0 {
				t.Errorf("%d VMs count as outdated, but nothing has changed", n)
			}
			s.ask("")
			s.until("quiet", func() bool { return s.says() == "" && len(getNodePool(t, s.name).Status.VMs) == 2 })
			s.passes(5)
			if s.left() != 2 {
				t.Fatalf("%d of the first VMs left, want both", s.left())
			}
			node = s.node(s.first[0])
			if node.Spec.Unschedulable != cordoned || node.Annotations[replacingAnnotation]+node.Annotations[cordonedAnnotation] != "" {
				t.Errorf("node cordoned %v with the annotations %v, want cordoned %v", node.Spec.Unschedulable, node.Annotations, cordoned)
			}
		})
	}
}

// Names that aren't those of VMs are forgotten and reported, and nothing else happens.
func TestReplaceRequestedUnknown(t *testing.T) {
	s := startAsked(t, "ask-unknown", 2, nil)
	drainEvents(s.r)
	s.ask("ask-other, " + s.name)
	s.passes(10)
	if s.asked() != "" || s.left() != 2 || s.most != 2 {
		t.Errorf("the annotation is %q, %d of the first VMs left", s.asked(), s.left())
	}
	if got := drainEvents(s.r); strings.Count(got, "has no VM ask-other, ask-unknown that could be replaced") != 1 {
		t.Errorf("events:\n%s\nwant one about both names", got)
	}
}

// While a node is protected or the pool paused, the request waits.
func TestReplaceRequestedWaits(t *testing.T) {
	s := startAsked(t, "ask-waits", 2, nil)
	node := s.node(s.first[1])
	node.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"}
	update(t, node)
	s.ask(s.first[1])
	s.passes(10)
	if s.left() != 2 || s.asked() == "" || !strings.Contains(s.says(), "is protected by "+v1alpha1.DoNotDisruptAnnotation) {
		t.Fatalf("%d left, asked for %q, says %q", s.left(), s.asked(), s.says())
	}
	pause := func(v string) {
		np := getNodePool(t, s.name)
		np.Annotations[v1alpha1.PausedAnnotation] = v
		update(t, &np)
	}
	pause("true")
	both := s.first[1] + ",ask-none"
	s.ask(both)
	node = s.node(s.first[1])
	delete(node.Annotations, v1alpha1.DoNotDisruptAnnotation)
	update(t, node)
	s.passes(10)
	if s.left() != 2 || s.asked() != both {
		t.Fatalf("paused: %d left, asked for %q", s.left(), s.asked())
	}
	pause("false")
	s.until("replaced", func() bool { return !s.has(s.first[1]) && s.quiet() })
}

// With fewer replicas, the named VM goes first and no other comes for it.
func TestReplaceRequestedScaleDown(t *testing.T) {
	s := startAsked(t, "ask-fewer", 3, nil)
	np := getNodePool(t, s.name)
	oldest := np.Status.VMs[0] // the last one to go otherwise
	for _, e := range np.Status.VMs {
		if !e.CreatedAt.After(oldest.CreatedAt.Time) {
			oldest = e
		}
	}
	np.Annotations = map[string]string{v1alpha1.ReplaceAnnotation: oldest.Name}
	np.Spec.Replicas = ptr(int32(2))
	update(t, &np)
	s.n = 2
	s.until("fewer", s.quiet)
	s.passes(10)
	if s.has(oldest.Name) || s.left() != 2 || s.most != 3 || !s.quiet() {
		t.Errorf("VMs %+v, at most %d; want all of the first but %s", getNodePool(t, s.name).Status.VMs, s.most, oldest.Name)
	}
}

// In a pool that replaces its outdated VMs anyway, the named one goes first.
func TestReplaceRequestedFirst(t *testing.T) {
	s := startReplacing(t, "ask-first", 3, nil)
	last := s.first[2]
	s.ask(last)
	s.change()
	s.until("one is gone", func() bool { return s.left() == 2 })
	if s.has(last) {
		t.Errorf("another VM went before %s", last)
	}
	s.until("replaced", s.finished)
}

// The pods of a node that doesn't work can't leave it: nothing there confirms that they have ended.
// Such a VM is replaced all the same, once the new one is up, unless it is protected.
func TestReplaceRequestedBroken(t *testing.T) {
	s := startAsked(t, "ask-broken", 2, nil)
	podOn(t, s.first[0], "broken-pod", owned("500m", func(pod *corev1.Pod) {
		pod.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	}))
	protect := func(on bool) {
		node := s.node(s.first[0])
		node.Annotations = map[string]string{}
		if on {
			node.Annotations[v1alpha1.DoNotDisruptAnnotation] = "true"
		}
		update(t, node)
	}
	protect(true)
	setNodeReady(t, s.first[0], false)
	s.ask(s.first[0])
	s.passes(10)
	if !s.has(s.first[0]) || !strings.Contains(s.says(), "is protected by") {
		t.Fatalf("while it is protected: says %q", s.says())
	}
	protect(false)
	s.until("replaced", func() bool { return !s.has(s.first[0]) && s.quiet() })
	if s.most != 3 || !s.has(s.first[1]) {
		t.Errorf("at most %d VMs, want the new one first, and the other one kept", s.most)
	}
}

// A node that breaks while its pods are being moved doesn't have to wait for the drain timeout.
func TestReplaceRequestedBreaks(t *testing.T) {
	s := startAsked(t, "ask-breaks", 2, nil)
	podOn(t, s.first[0], "breaking-pod", owned("500m", nil)) // passes only end pods with the pool's prefix
	s.ask(s.first[0])
	s.moving()
	s.passes(3)
	if !s.has(s.first[0]) {
		t.Fatal("replaced with a pod on its node")
	}
	setNodeReady(t, s.first[0], false)
	s.passes(2)
	for _, e := range getNodePool(t, s.name).Status.VMs {
		if e.Name == s.first[0] && e.Phase != v1alpha1.VMPhaseDeleting {
			t.Errorf("%s is %s a minute after its node broke; says %q", e.Name, e.Phase, s.says())
		}
	}
}

// That goes only for VMs that somebody named. Others may recover, and are up to spec.repair.
func TestReplaceOutdatedBroken(t *testing.T) {
	s := startReplacing(t, "old-broken", 2, nil)
	for i, name := range s.first {
		podOn(t, name, "old-broken-pod-"+string(rune('a'+i))+"-stays", owned("500m", func(pod *corev1.Pod) {
			pod.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
		}))
	}
	setNodeReady(t, s.first[0], false)
	s.change()
	s.passes(40)
	if s.left() != 2 {
		t.Errorf("%d of the first VMs left, want 2; says %q", s.left(), s.says())
	}
	setNodeReady(t, s.first[0], true)
	s.passes(4)
	if node := s.node(s.first[0]); s.left() != 2 || node.Spec.Unschedulable {
		t.Errorf("after it recovered: %d of the first VMs left, cordoned: %v; says %q", s.left(), node.Spec.Unschedulable, s.says())
	}
}
