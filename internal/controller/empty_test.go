package controller

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// emptySetup returns a node pool that has grown from replicas to n VMs, whose nodes are Ready
// and run nothing, and a function that lets time pass.
func emptySetup(t *testing.T, name string, replicas, n int32, mutate func(*v1alpha1.VMNodePoolSpec)) (*fakeProxmox, *VMNodePoolReconciler, func(time.Duration)) {
	t.Helper()
	pve, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) {
		s.Replicas = ptr(replicas)
		if mutate != nil {
			mutate(s)
		}
	})
	r.DrainTimeout = time.Hour
	now := time.Now()
	r.Now = func() time.Time { return now }
	growTo(t, r, name, n)
	if got := vmsLeft(t, name); got != int(n) {
		t.Fatalf("the pool has %d VMs, want %d", got, n)
	}
	return pve, r, func(d time.Duration) {
		t.Helper()
		now = now.Add(d)
		mustReconcile(t, r, name)
	}
}

func vmsLeft(t *testing.T, name string) int {
	t.Helper()
	np := getNodePool(t, name)
	return len(activeVMs(np.Status.VMs))
}

func nodeOf(t *testing.T, name string, i int) *corev1.Node {
	t.Helper()
	np := getNodePool(t, name)
	var node corev1.Node
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: np.Status.VMs[i].Name}, &node); err != nil {
		t.Fatal(err)
	}
	return &node
}

func update(t *testing.T, obj client.Object) {
	t.Helper()
	if err := k8sClient.Update(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyNodesGo(t *testing.T) {
	const name = "empty"
	_, r, pass := emptySetup(t, name, 0, 2, nil)
	busy := nodeOf(t, name, 0).Name
	pod := podOn(t, busy, "empty-busy", nil)
	pass(2 * time.Minute)
	pass(4 * time.Minute)
	if n := vmsLeft(t, name); n != 2 || nodeOf(t, name, 1).Spec.Unschedulable {
		t.Fatalf("%d VMs, cordoned = %v before consolidateAfter", n, nodeOf(t, name, 1).Spec.Unschedulable)
	}
	// First it is only cordoned. Another replica then carries on.
	pass(2 * time.Minute)
	if n := vmsLeft(t, name); n != 2 || !nodeOf(t, name, 1).Spec.Unschedulable {
		t.Fatalf("%d VMs, cordoned = %v; want the node cordoned first", n, nodeOf(t, name, 1).Spec.Unschedulable)
	}
	now := r.Now().Add(removingPause + time.Second)
	next := newNodePoolReconciler(r.Proxmox.(*fakeProxmox))
	next.ScaleForPods, next.ResyncPeriod, next.DrainTimeout = true, r.ResyncPeriod, r.DrainTimeout
	next.Now = func() time.Time { return now }
	mustReconcile(t, next, name)
	np := getNodePool(t, name)
	if n := vmsLeft(t, name); n != 1 || np.Status.DesiredReplicas != 1 || np.Status.VMs[0].Name != busy {
		t.Fatalf("%d VMs, desiredReplicas = %d, first = %s; want only %s", n, np.Status.DesiredReplicas, np.Status.VMs[0].Name, busy)
	}
	// The last one goes too, down to zero, and no VM comes back.
	removeNow(t, pod)
	for range 12 {
		now = now.Add(time.Minute)
		mustReconcile(t, next, name)
	}
	np = getNodePool(t, name)
	if len(np.Status.VMs) != 0 || np.Status.DesiredReplicas != 0 || !nodeGone(t, busy) {
		t.Errorf("status = %+v, node gone = %v; want nothing left", np.Status.VMs, nodeGone(t, busy))
	}
}

// Whatever happens in these cases, no VM may go.
func TestEmptyNodesStay(t *testing.T) {
	daemon := func(p *corev1.Pod) {
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "d", UID: "1", Controller: ptr(true)}}
	}
	for _, tt := range []struct {
		name     string
		replicas int32
		spec     func(*v1alpha1.VMNodePoolSpec)
		change   func(t *testing.T, name string, r *VMNodePoolReconciler)
		gone     bool // the opposite, to prove that the setup works
	}{
		{name: "daemonset", gone: true, change: func(t *testing.T, name string, _ *VMNodePoolReconciler) {
			podOn(t, nodeOf(t, name, 0).Name, name+"-pod", daemon)
		}},
		{name: "replicas", replicas: 1},
		{name: "never", spec: func(s *v1alpha1.VMNodePoolSpec) { s.Disruption.ConsolidateAfter = "Never" }},
		{name: "long", spec: func(s *v1alpha1.VMNodePoolSpec) { s.Disruption.ConsolidateAfter = "2h" }},
		{name: "pod", change: func(t *testing.T, name string, _ *VMNodePoolReconciler) {
			podOn(t, nodeOf(t, name, 0).Name, name+"-pod", nil)
		}},
		{name: "no-drain", change: func(_ *testing.T, _ string, r *VMNodePoolReconciler) { r.DrainTimeout = 0 }},
		{name: "do-not-disrupt", change: func(t *testing.T, name string, _ *VMNodePoolReconciler) {
			node := nodeOf(t, name, 0)
			node.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"}
			update(t, node)
		}},
		{name: "cordoned", change: func(t *testing.T, name string, _ *VMNodePoolReconciler) {
			node := nodeOf(t, name, 0)
			node.Spec.Unschedulable = true
			update(t, node)
		}},
		{name: "not-ready", change: func(t *testing.T, name string, _ *VMNodePoolReconciler) {
			node := nodeOf(t, name, 0)
			node.Status.Conditions[0].Status = corev1.ConditionUnknown
			if err := k8sClient.Status().Update(context.Background(), node); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "not-joined", change: func(t *testing.T, name string, _ *VMNodePoolReconciler) {
			if err := k8sClient.Delete(context.Background(), nodeOf(t, name, 0)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "unreadable", change: func(_ *testing.T, _ string, r *VMNodePoolReconciler) { r.Reader = failingLists{k8sClient} }},
		{name: "no-join", change: func(t *testing.T, name string, _ *VMNodePoolReconciler) {
			if err := k8sClient.Delete(context.Background(), &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: name}}); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name := "stay-" + tt.name
			_, r, pass := emptySetup(t, name, tt.replicas, 1, tt.spec)
			if tt.change != nil {
				tt.change(t, name, r)
			}
			for range 15 {
				pass(time.Minute)
			}
			if n := vmsLeft(t, name); (n == 0) != tt.gone {
				t.Errorf("%d VMs left, want gone = %v; status = %+v", n, tt.gone, getNodePool(t, name).Status)
			}
			if tt.name == "cordoned" && !nodeOf(t, name, 0).Spec.Unschedulable {
				t.Error("uncordoned a node that somebody else cordoned")
			}
		})
	}
}

// Between the cordon and the deletion, everything that needs the node saves it.
func TestEmptyNodeIsSaved(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(t *testing.T, name string)
	}{
		{"pod-landed", func(t *testing.T, name string) { podOn(t, nodeOf(t, name, 0).Name, name+"-pod", nil) }},
		{"never", func(t *testing.T, name string) {
			np := getNodePool(t, name)
			np.Spec.Disruption.ConsolidateAfter = "Never"
			update(t, &np)
		}},
		{"replicas", func(t *testing.T, name string) { scaleTo(t, name, 1) }},
		{"protected", func(t *testing.T, name string) {
			node := nodeOf(t, name, 0)
			node.Annotations[v1alpha1.DoNotDisruptAnnotation] = "true"
			update(t, node)
		}},
		{"uncordoned", func(t *testing.T, name string) {
			node := nodeOf(t, name, 0)
			node.Spec.Unschedulable = false
			update(t, node)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name := "saved-" + tt.name
			_, _, pass := emptySetup(t, name, 0, 1, nil)
			pass(time.Minute)
			pass(6 * time.Minute)
			if !nodeOf(t, name, 0).Spec.Unschedulable {
				t.Fatal("the empty node isn't cordoned")
			}
			tt.change(t, name)
			pass(removingPause + time.Second)
			node := nodeOf(t, name, 0)
			if n := vmsLeft(t, name); n != 1 || node.Spec.Unschedulable || node.Annotations[removingAnnotation] != "" {
				t.Errorf("%d VMs, cordoned = %v, annotations = %v; want the node back in use", n, node.Spec.Unschedulable, node.Annotations)
			}
		})
	}
}

// A pod that starts to wait while a node is about to go gets that node, not a new VM.
func TestEmptyNodeForNewPod(t *testing.T) {
	const name = "empty-newpod"
	_, r, pass := emptySetup(t, name, 0, 1, nil)
	pass(time.Minute)
	pass(6 * time.Minute)
	if !nodeOf(t, name, 0).Spec.Unschedulable {
		t.Fatal("the empty node isn't cordoned")
	}
	pod := podOn(t, "", name+"-pod", func(p *corev1.Pod) {
		requesting("1")(p)
		p.Spec.NodeSelector = map[string]string{nodePoolLabel: name}
	})
	pod.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.NewTime(r.Now().Add(2 * time.Second)),
	}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	defer removeNow(t, pod)
	pass(5 * time.Second) // too young to count, but the node waits for it
	if n := vmsLeft(t, name); n != 1 {
		t.Fatal("the VM went although a pod has just begun to wait")
	}
	pass(10 * time.Second)
	np := getNodePool(t, name)
	if node := nodeOf(t, name, 0); node.Spec.Unschedulable || len(np.Status.VMs) != 1 || np.Status.DesiredReplicas != 1 {
		t.Fatalf("cordoned = %v, %d VMs, desiredReplicas = %d; want the node back and no new VM", node.Spec.Unschedulable, len(np.Status.VMs), np.Status.DesiredReplicas)
	}
	// The scheduler doesn't take it all the same: such a pod can't hold the node forever.
	for range 12 {
		pass(time.Minute)
	}
	if np = getNodePool(t, name); len(np.Status.VMs) > 1 || np.Status.DesiredReplicas > 1 {
		t.Errorf("%d VMs, desiredReplicas = %d for a pod that no VM helps", len(np.Status.VMs), np.Status.DesiredReplicas)
	}
}

// The same with another pool that would be chosen for a new VM.
func TestEmptyNodeOfAnotherPool(t *testing.T) {
	const name, other = "empty-pool-b", "empty-pool-a"
	pve, r, pass := emptySetup(t, name, 0, 1, nil)
	scalingPool(t, pve, other, func(s *v1alpha1.VMNodePoolSpec) { s.Replicas = ptr(int32(0)) })
	mustReconcile(t, r, other)
	pass(time.Minute)
	pass(6 * time.Minute)
	pod := podOn(t, "", "empty-pool-pod", func(p *corev1.Pod) {
		requesting("1")(p)
		p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{Key: nodePoolLabel, Operator: corev1.NodeSelectorOpIn, Values: []string{name, other}}},
		}}}}}
	})
	pod.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.NewTime(r.Now().Add(time.Second)),
	}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	defer removeNow(t, pod)
	now := r.Now().Add(12 * time.Second)
	r.Now = func() time.Time { return now }
	mustReconcile(t, r, other)
	mustReconcile(t, r, name)
	if n := vmsLeft(t, other); n != 0 {
		t.Errorf("pool %s got %d VMs although pool %s has a node", other, n, name)
	}
	if n := vmsLeft(t, name); n != 1 || nodeOf(t, name, 0).Spec.Unschedulable {
		t.Errorf("%d VMs, cordoned = %v; want the node back in use", n, nodeOf(t, name, 0).Spec.Unschedulable)
	}
}

// growTo gives a node pool n VMs with nodes, as if pending pods had needed them.
func growTo(t *testing.T, r *VMNodePoolReconciler, name string, n int32) {
	t.Helper()
	set := func(replicas *int32) *int32 {
		np := getNodePool(t, name)
		old := np.Spec.Replicas
		np.Spec.Replicas = replicas
		if err := k8sClient.Update(context.Background(), &np); err != nil {
			t.Fatal(err)
		}
		return old
	}
	old := set(ptr(n))
	for range 5 {
		mustReconcile(t, r, name)
	}
	set(old)
	joinNodes(t, name, time.Hour)
}
