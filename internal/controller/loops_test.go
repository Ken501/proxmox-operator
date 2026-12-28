package controller

import (
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// waitingPod creates a pod that has had no place for age.
func waitingPod(t *testing.T, name, pool string, at time.Time, mutate func(*corev1.Pod)) *corev1.Pod {
	t.Helper()
	pod := podOn(t, "", name, func(p *corev1.Pod) {
		p.Spec.NodeSelector = map[string]string{nodePoolLabel: pool}
		mutate(p)
	})
	pod.Status.Conditions = []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.NewTime(at),
	}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	return pod
}

// live lets the pool run for a while: every minute, new VMs join as nodes. It returns how
// many VMs there were in total.
func live(t *testing.T, name string, minutes int, pass func(time.Duration), joined func(*corev1.Node)) int {
	t.Helper()
	seen := map[string]bool{}
	for range minutes {
		pass(time.Minute)
		np := getNodePool(t, name)
		for _, e := range np.Status.VMs {
			if seen[e.Name] {
				continue
			}
			seen[e.Name] = true
		}
		joinNodes(t, name, time.Hour)
		if joined != nil {
			for i, e := range np.Status.VMs {
				if e.Phase != v1alpha1.VMPhaseDeleting {
					joined(nodeOf(t, name, i))
				}
			}
		}
	}
	return len(seen)
}

// A label that somebody gave one node isn't on new ones.
func TestLoopHandLabel(t *testing.T) {
	const name = "loop-label"
	_, r, pass := emptySetup(t, name, 1, 1, nil)
	node := nodeOf(t, name, 0)
	node.Labels["example.com/disk"] = "ssd"
	update(t, node)
	podOn(t, node.Name, name+"-busy", requesting("1500m"))
	pod := waitingPod(t, name+"-pod", name, r.Now().Add(-time.Minute), func(p *corev1.Pod) {
		requesting("1")(p)
		p.Spec.NodeSelector["example.com/disk"] = "ssd"
	})
	defer removeNow(t, pod)
	if n := live(t, name, 40, pass, nil); n != 1 {
		t.Errorf("%d VMs were made for a pod that none of them helps", n-1)
	}
}

// The nodes offer less than was expected, so the pod doesn't fit after all.
func TestLoopSmallerThanExpected(t *testing.T) {
	const name = "loop-small"
	_, r, pass := emptySetup(t, name, 0, 0, nil)
	pod := waitingPod(t, name+"-pod", name, r.Now().Add(-time.Minute), requesting("1900m"))
	defer removeNow(t, pod)
	n := live(t, name, 60, pass, func(node *corev1.Node) {
		if node.Status.Allocatable.Cpu().MilliValue() == 1500 {
			return
		}
		node.Status.Allocatable[corev1.ResourceCPU] = resource.MustParse("1500m")
		if err := k8sClient.Status().Update(context.Background(), node); err != nil {
			t.Fatal(err)
		}
	})
	if n != 1 {
		t.Errorf("%d VMs were made one after another for a pod that doesn't fit on them, want only the first", n)
	}
	if left := vmsLeft(t, name); left != 0 {
		t.Errorf("%d useless VMs stayed", left)
	}
}

// A node that has been gone for long isn't on its way anymore.
func TestLoopDeadNode(t *testing.T) {
	const name = "loop-dead"
	_, r, pass := emptySetup(t, name, 1, 1, nil)
	node := nodeOf(t, name, 0)
	node.Status.Conditions[0].Status = corev1.ConditionUnknown
	node.Status.Conditions[0].LastTransitionTime = metav1.NewTime(r.Now())
	if err := k8sClient.Status().Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	pod := waitingPod(t, name+"-pod", name, r.Now(), requesting("1"))
	defer removeNow(t, pod)
	pass(2 * time.Minute)
	if n := vmsLeft(t, name); n != 1 {
		t.Fatalf("%d VMs; a node that is only restarting must not be replaced", n)
	}
	pass(10 * time.Minute)
	if n := vmsLeft(t, name); n != 2 {
		t.Errorf("%d VMs, want another one for the pods of a dead node", n)
	}
}

// Whatever keeps the pod off the new nodes, here a taint that the pool doesn't know about, the
// VMs come less and less often.
func TestLoopUnknownReason(t *testing.T) {
	const name = "loop-taint"
	_, r, pass := emptySetup(t, name, 0, 0, nil)
	pod := waitingPod(t, name+"-pod", name, r.Now().Add(-time.Minute), requesting("1"))
	defer removeNow(t, pod)
	n := live(t, name, 120, pass, func(node *corev1.Node) {
		if len(node.Spec.Taints) == 0 {
			node.Spec.Taints = []corev1.Taint{{Key: "example.com/agent-not-ready", Effect: corev1.TaintEffectNoSchedule}}
			update(t, node)
		}
	})
	if n < 2 || n > 5 {
		t.Errorf("%d VMs in two hours, want a few", n)
	}
}

// Pods that come over some time, as a Deployment makes them, aren't held up: the VMs added for
// the first ones are only on their way.
func TestLoopNotForBursts(t *testing.T) {
	const name = "loop-burst"
	_, r, pass := emptySetup(t, name, 0, 0, nil)
	for i, want := range []int32{1, 2, 3} {
		for _, half := range []string{"a", "b"} {
			pod := waitingPod(t, fmt.Sprintf("%s-%d%s", name, i, half), name, r.Now().Add(-time.Minute), requesting("1"))
			defer removeNow(t, pod)
		}
		pass(5 * time.Second)
		if n, c := scaling(t, name); n != want {
			t.Fatalf("desiredReplicas = %d after %d pods, want %d; %s", n, 2*(i+1), want, c.Message)
		}
	}
	for uid, tried := range r.tried {
		if tried.times != 1 {
			t.Errorf("pod %s counts as tried %d times, want once", uid, tried.times)
		}
	}
}

// A pass that can't store how many VMs it adds hasn't tried anything: the next one adds them.
func TestLoopNotAfterConflict(t *testing.T) {
	const name = "loop-conflict"
	pve, r := demandSetup(t, name, nil)
	podOn(t, getNodePool(t, name).Status.VMs[0].Name, name+"-running", requesting("1500m"))
	pending(t, name, 1, "1", time.Minute)
	pve.before = func(string) { // somebody changes the pool while the operator works on it
		pve.before = nil
		np := getNodePool(t, name)
		np.Labels = map[string]string{"changed": "true"}
		if err := k8sClient.Update(context.Background(), &np); err != nil {
			t.Error(err)
		}
	}
	_ = reconcileOnce(t, r, name)
	if n, _ := scaling(t, name); n != 1 || pve.before != nil {
		t.Fatalf("desiredReplicas = %d after a conflict, want 1", n)
	}
	mustReconcile(t, r, name)
	if n, c := scaling(t, name); n != 2 {
		t.Errorf("desiredReplicas = %d, condition = %+v; want 2", n, c)
	}
	if len(r.tried) != 1 {
		t.Errorf("%d pods remembered once VMs are added for one", len(r.tried))
	}
}
