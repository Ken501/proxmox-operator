package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func underused(s *v1alpha1.VMNodePoolSpec) {
	s.Disruption.ConsolidationPolicy = v1alpha1.WhenEmptyOrUnderutilized
}

// owned makes a pod one that a ReplicaSet would create again.
func owned(cpu string, more func(*corev1.Pod)) func(*corev1.Pod) {
	return func(pod *corev1.Pod) {
		yes := true
		pod.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "r", UID: "r", Controller: &yes}}
		requesting(cpu)(pod)
		if more != nil {
			more(pod)
		}
	}
}

// stopPods does what kubelets do with pods that are being deleted, for those whose name begins
// with prefix. It returns how many.
func stopPods(t *testing.T, prefix string) int {
	t.Helper()
	var pods corev1.PodList
	if err := k8sClient.List(context.Background(), &pods); err != nil {
		t.Fatal(err)
	}
	n := 0
	for i := range pods.Items {
		if pods.Items[i].DeletionTimestamp != nil && strings.HasPrefix(pods.Items[i].Name, prefix) {
			n++
			if err := k8sClient.Delete(context.Background(), &pods.Items[i], client.GracePeriodSeconds(0)); client.IgnoreNotFound(err) != nil {
				t.Fatal(err)
			}
		}
	}
	return n
}

func setNodeReady(t *testing.T, name string, ready bool) {
	t.Helper()
	var node corev1.Node
	if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: name}, &node); err != nil {
		t.Fatal(err)
	}
	for i := range node.Status.Conditions {
		if c := &node.Status.Conditions[i]; c.Type == corev1.NodeReady {
			c.Status = map[bool]corev1.ConditionStatus{true: corev1.ConditionTrue, false: corev1.ConditionFalse}[ready]
		}
	}
	if err := k8sClient.Status().Update(context.Background(), &node); err != nil {
		t.Fatal(err)
	}
}

func cordonedNodes(t *testing.T, name string) int {
	t.Helper()
	n := 0
	for i := range getNodePool(t, name).Status.VMs {
		if nodeOf(t, name, i).Spec.Unschedulable {
			n++
		}
	}
	return n
}

func TestUnderusedNodeGoes(t *testing.T) {
	const name = "underused"
	_, _, pass := emptySetup(t, name, 0, 2, underused)
	podOn(t, nodeOf(t, name, 0).Name, "underused-a", owned("100m", nil))
	podOn(t, nodeOf(t, name, 1).Name, "underused-b", owned("100m", nil))
	pass(time.Minute)
	if n := cordonedNodes(t, name); n != 0 {
		t.Fatalf("%d nodes are cordoned at once", n)
	}
	stopped := 0
	for range 40 {
		pass(time.Minute)
		if n := cordonedNodes(t, name); n > 1 {
			t.Fatalf("%d nodes are being emptied, want one at a time", n)
		}
		stopped += stopPods(t, name+"-")
		if vmsLeft(t, name) == 1 {
			break
		}
	}
	for range 5 {
		pass(time.Minute)
	}
	if n := vmsLeft(t, name); n != 1 || cordonedNodes(t, name) != 0 || stopped != 1 {
		t.Errorf("%d VMs left, %d cordoned, %d pods moved; want 1 VM in use and 1 pod", n, cordonedNodes(t, name), stopped)
	}
}

func TestUnderusedNodeStays(t *testing.T) {
	for name, tt := range map[string]struct {
		spec func(*v1alpha1.VMNodePoolSpec)
		pod  func(*corev1.Pod)
	}{
		"policy":    {spec: nil, pod: owned("100m", nil)},
		"no-room":   {spec: underused, pod: owned("1500m", nil)},
		"alone":     {spec: underused, pod: requesting("100m")},
		"protected": {spec: underused, pod: owned("100m", func(p *corev1.Pod) { p.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"} })},
		"budget": {spec: func(s *v1alpha1.VMNodePoolSpec) {
			underused(s)
			s.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0", Reasons: []v1alpha1.DisruptionReason{v1alpha1.DisruptionUnderutilized}}}
		}, pod: owned("100m", nil)},
	} {
		t.Run(name, func(t *testing.T) {
			pool := "stays-" + name
			_, _, pass := emptySetup(t, pool, 0, 2, tt.spec)
			for i, suffix := range []string{"-a", "-b"} {
				podOn(t, nodeOf(t, pool, i).Name, pool+suffix, tt.pod)
			}
			for range 15 {
				pass(time.Minute)
				if n := cordonedNodes(t, pool); n != 0 {
					t.Fatalf("%d nodes are being emptied", n)
				}
			}
			if n := vmsLeft(t, pool); n != 2 {
				t.Errorf("%d VMs left, want 2", n)
			}
		})
	}
}

// A move that has begun stops when it no longer makes sense, and isn't tried again at once.
func TestUnderusedNodeStops(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, r *VMNodePoolReconciler, pool, other string){
		"room": func(t *testing.T, _ *VMNodePoolReconciler, _, other string) { // somebody else took it
			podOn(t, other, "stops-room-new", owned("1500m", nil))
		},
		"budget": func(t *testing.T, _ *VMNodePoolReconciler, pool, _ string) {
			np := getNodePool(t, pool)
			np.Spec.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0"}}
			update(t, &np)
		},
		"policy": func(t *testing.T, _ *VMNodePoolReconciler, pool, _ string) {
			np := getNodePool(t, pool)
			np.Spec.Disruption.ConsolidationPolicy = v1alpha1.WhenEmpty
			update(t, &np)
		},
		"timeout":  func(_ *testing.T, r *VMNodePoolReconciler, _, _ string) { r.DrainTimeout = time.Second },
		"replicas": func(t *testing.T, _ *VMNodePoolReconciler, pool, _ string) { scaleTo(t, pool, 2) },
		"off": func(t *testing.T, _ *VMNodePoolReconciler, pool, _ string) {
			np := getNodePool(t, pool)
			np.Spec.Disruption.ConsolidateAfter = "Never"
			update(t, &np)
		},
		"other-node-lost": func(t *testing.T, _ *VMNodePoolReconciler, _, other string) { setNodeReady(t, other, false) },
		"other-node-tainted": func(t *testing.T, _ *VMNodePoolReconciler, _, other string) {
			var node corev1.Node
			if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: other}, &node); err != nil {
				t.Fatal(err)
			}
			node.Spec.Taints = append(node.Spec.Taints, corev1.Taint{Key: "maintenance", Effect: corev1.TaintEffectNoSchedule})
			update(t, &node)
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := "stops-" + name
			_, r, pass := emptySetup(t, pool, 0, 2, underused)
			for i, suffix := range []string{"-a", "-b"} {
				podOn(t, nodeOf(t, pool, i).Name, pool+suffix, owned("400m", nil))
			}
			for i := 0; i < 30 && cordonedNodes(t, pool) == 0; i++ {
				pass(time.Minute)
			}
			if cordonedNodes(t, pool) != 1 {
				t.Fatal("no node is being emptied")
			}
			other := nodeOf(t, pool, 0)
			if other.Spec.Unschedulable {
				other = nodeOf(t, pool, 1)
			}
			change(t, r, pool, other.Name)
			// Until long before it may be tried again.
			for range 3 {
				pass(time.Minute)
				if n := cordonedNodes(t, pool); n != 0 {
					t.Fatalf("%d nodes are still being emptied", n)
				}
			}
			if n := stopPods(t, pool+"-"); n != 0 || vmsLeft(t, pool) != 2 {
				t.Errorf("%d pods were evicted, %d VMs left; want none and 2", n, vmsLeft(t, pool))
			}
		})
	}
}

func TestUnderusedNodeDryRun(t *testing.T) {
	const name = "underused-dry"
	_, _, pass := emptySetup(t, name, 0, 2, underused)
	np := getNodePool(t, name)
	np.Annotations = map[string]string{v1alpha1.ConsolidationDryRunAnnotation: "true"}
	update(t, &np)
	for i, suffix := range []string{"-a", "-b"} {
		podOn(t, nodeOf(t, name, i).Name, name+suffix, owned("100m", nil))
	}
	for range 20 {
		pass(time.Minute)
	}
	if _, c := scaling(t, name); vmsLeft(t, name) != 2 || cordonedNodes(t, name) != 0 || strings.Count(c.Message, "would go: its 1 pod(s)") != 1 {
		t.Errorf("%d VMs, %d cordoned, condition %q", vmsLeft(t, name), cordonedNodes(t, name), c.Message)
	}
}

func TestUnderusedNodeWithPodDisruptionBudget(t *testing.T) {
	const name = "underused-pdb"
	_, _, pass := emptySetup(t, name, 0, 2, underused)
	for i, suffix := range []string{"-a", "-b"} {
		pod := podOn(t, nodeOf(t, name, i).Name, name+suffix, owned("100m", func(p *corev1.Pod) { p.Labels = map[string]string{"app": name} }))
		// The API server lets pods that aren't Ready go in spite of a budget.
		pod.Status.Phase = corev1.PodRunning
		pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
	}
	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
		Spec:       policyv1.PodDisruptionBudgetSpec{MinAvailable: ptr(intstr.FromInt32(2)), Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}},
	}
	create(t, pdb)
	pdb.Status = policyv1.PodDisruptionBudgetStatus{ObservedGeneration: pdb.Generation, CurrentHealthy: 2, DesiredHealthy: 2, ExpectedPods: 2}
	if err := k8sClient.Status().Update(context.Background(), pdb); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		pass(time.Minute)
		if n := cordonedNodes(t, name); n != 0 {
			t.Fatalf("%d nodes are being emptied", n)
		}
	}
	if _, c := scaling(t, name); !strings.Contains(c.Message, "a PodDisruptionBudget holds pod default/underused-pdb") {
		t.Errorf("condition = %q", c.Message)
	}
}

// Two pools must not both count on the same room.
func TestUnderusedNodesOfTwoPools(t *testing.T) {
	const a, b = "underused-two-a", "underused-two-b"
	pve, r, pass := emptySetup(t, a, 0, 1, underused)
	scalingPool(t, pve, b, func(s *v1alpha1.VMNodePoolSpec) { s.Replicas = ptr(int32(0)); underused(s) })
	np := getNodePool(t, b)
	np.Status.DesiredReplicas = 1
	if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		mustReconcile(t, r, b)
	}
	joinNodes(t, b, time.Hour)
	podOn(t, nodeOf(t, a, 0).Name, a+"-p", owned("1", nil))
	podOn(t, nodeOf(t, b, 0).Name, b+"-p", owned("1", nil))
	for range 40 {
		pass(time.Minute)
		mustReconcile(t, r, b)
		if cordonedNodes(t, a)+cordonedNodes(t, b) > 1 {
			t.Fatal("the nodes of both pools are being emptied")
		}
		stopPods(t, "underused-two-")
	}
	if n := vmsLeft(t, a) + vmsLeft(t, b); n != 1 {
		t.Errorf("%d VMs left, want 1", n)
	}
}

// The state is on the node and in the status, so another replica goes on with it.
func TestUnderusedNodeTakeover(t *testing.T) {
	const name = "underused-takeover"
	_, r, pass := emptySetup(t, name, 0, 2, underused)
	for i, suffix := range []string{"-a", "-b"} {
		podOn(t, nodeOf(t, name, i).Name, name+suffix, owned("100m", nil))
	}
	stopped := 0
	for range 60 {
		r.emptyChecks, r.moves, r.tried = nil, nil, nil // all that a new replica doesn't know
		pass(30 * time.Second)
		if n := cordonedNodes(t, name); n > 1 {
			t.Fatalf("%d nodes are being emptied", n)
		}
		stopped += stopPods(t, name+"-")
	}
	if n := vmsLeft(t, name); n != 1 || stopped != 1 {
		t.Errorf("%d VMs left, %d pods moved; want 1 and 1", n, stopped)
	}
}

// The scheduler finds no place for a pod that was moved, for a reason the operator doesn't know:
// its old node is used again, and no VM is added.
func TestUnderusedNodeForPodWithoutPlace(t *testing.T) {
	const name = "underused-back"
	_, r, pass := emptySetup(t, name, 0, 2, underused)
	for i, suffix := range []string{"-a", "-b"} {
		podOn(t, nodeOf(t, name, i).Name, name+suffix, owned("400m", nil))
	}
	for i := 0; i < 40 && stopPods(t, name+"-") == 0; i++ {
		pass(30 * time.Second)
	}
	if cordonedNodes(t, name) != 1 {
		t.Fatal("no node is being emptied")
	}
	pod := podOn(t, "", name+"-new", owned("400m", func(p *corev1.Pod) { p.Spec.NodeSelector = map[string]string{nodePoolLabel: name} }))
	pod.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.NewTime(r.Now().Add(time.Second)),
	}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	defer removeNow(t, pod)
	pass(podSettle + 2*time.Second)
	if n := cordonedNodes(t, name); n != 0 {
		t.Errorf("%d nodes are still cordoned", n)
	}
	for range 3 {
		pass(time.Minute)
	}
	if n, _ := scaling(t, name); n != 2 || vmsLeft(t, name) != 2 {
		t.Errorf("desiredReplicas = %d, %d VMs; want 2 and 2", n, vmsLeft(t, name))
	}
}

// A node that is protected while it is being emptied stays with its pod. The other one goes instead.
func TestUnderusedNodeProtectedMeanwhile(t *testing.T) {
	const name = "underused-protect"
	_, _, pass := emptySetup(t, name, 0, 2, underused)
	for i, suffix := range []string{"-a", "-b"} {
		podOn(t, nodeOf(t, name, i).Name, name+suffix, owned("400m", nil))
	}
	for i := 0; i < 30 && cordonedNodes(t, name) == 0; i++ {
		pass(time.Minute)
	}
	node := nodeOf(t, name, 0)
	if !node.Spec.Unschedulable {
		node = nodeOf(t, name, 1)
	}
	if !node.Spec.Unschedulable {
		t.Fatal("no node is being emptied")
	}
	node.Annotations[v1alpha1.DoNotDisruptAnnotation] = "true"
	update(t, node)
	for range 20 {
		pass(time.Minute)
		var now corev1.Node
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(node), &now); err != nil || now.Spec.Unschedulable {
			t.Fatalf("the protected node is cordoned = %v, %v", now.Spec.Unschedulable, err)
		}
		stopPods(t, name+"-")
	}
	var pods corev1.PodList
	if err := k8sClient.List(context.Background(), &pods, client.MatchingFields{"spec.nodeName": node.Name}); err != nil {
		t.Fatal(err)
	}
	if len(pods.Items) != 1 || vmsLeft(t, name) != 1 {
		t.Errorf("%d pods on the protected node, %d VMs left; want 1 and 1", len(pods.Items), vmsLeft(t, name))
	}
}
