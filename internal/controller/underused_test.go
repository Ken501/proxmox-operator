package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
		"timeout": func(_ *testing.T, r *VMNodePoolReconciler, _, _ string) { r.DrainTimeout = time.Second },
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
