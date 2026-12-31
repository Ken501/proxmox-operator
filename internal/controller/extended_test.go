package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/types"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
)

const gpuResource = corev1.ResourceName("example.com/gpu")

func withGPU(n v1alpha1.ResourceCount) func(*v1alpha1.VMNodePoolSpec) {
	return func(s *v1alpha1.VMNodePoolSpec) {
		s.Replicas = ptr(int32(0))
		if n > 0 {
			s.Kubernetes = &v1alpha1.KubernetesNode{ExtendedResources: map[corev1.ResourceName]v1alpha1.ResourceCount{gpuResource: n}}
		}
	}
}

// pendingGPU is a pod that has waited for GPUs.
func pendingGPU(t *testing.T, name, gpus string) *corev1.Pod {
	t.Helper()
	pod := pending(t, name, 1, "100m", 2*time.Minute)[0]
	removeNow(t, pod)
	pod = podOn(t, "", name+"-gpu", func(p *corev1.Pod) {
		list := corev1.ResourceList{gpuResource: resource.MustParse(gpus)}
		p.Spec.Containers[0].Resources = corev1.ResourceRequirements{Requests: list, Limits: list}
	})
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable}}
	pod.Status.Conditions[0].LastTransitionTime.Time = time.Now().Add(-2 * time.Minute)
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	return pod
}

func offerGPU(t *testing.T, name, gpus string) {
	t.Helper()
	for _, e := range getNodePool(t, name).Status.VMs {
		var node corev1.Node
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: e.Name}, &node); apierrors.IsNotFound(err) {
			continue // it hasn't joined yet
		} else if err != nil {
			t.Fatal(err)
		}
		node.Status.Capacity[gpuResource] = resource.MustParse(gpus)
		node.Status.Allocatable[gpuResource] = resource.MustParse(gpus)
		if err := k8sClient.Status().Update(context.Background(), &node); err != nil {
			t.Fatal(err)
		}
	}
}

// A pool without a node grows for a pod that asks for a GPU when it says that its nodes have some.
func TestExtendedResourcesFromZero(t *testing.T) {
	for name, tt := range map[string]struct {
		says v1alpha1.ResourceCount
		asks string
		want int32
	}{"none": {0, "1", 0}, "one": {1, "1", 1}, "too-many": {1, "2", 0}, "several": {4, "2", 1}} {
		t.Run(name, func(t *testing.T) {
			pool := "gpu-zero-" + name
			_, r := demandSetup(t, pool, withGPU(tt.says))
			defer removeNow(t, pendingGPU(t, pool, tt.asks))
			mustReconcile(t, r, pool)
			if n, c := scaling(t, pool); n != tt.want {
				t.Errorf("desiredReplicas = %d, want %d; condition = %+v", n, tt.want, c)
			}
		})
	}
}

// The device plugin starts after the node is Ready. Until then the pod waits, without another VM
// and without this one going as an empty one.
func TestExtendedResourcesLate(t *testing.T) {
	const name = "gpu-late"
	_, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) {
		withGPU(1)(s)
		s.Disruption.ConsolidateAfter = "1m"
	})
	r.DrainTimeout = DefaultDrainTimeout
	begin := time.Now()
	now := begin
	r.Now = func() time.Time { return now }
	pod := pendingGPU(t, name, "1")
	for range 5 {
		mustReconcile(t, r, name)
	}
	joinNodes(t, name, 0)
	pass := func(until time.Duration) {
		for ; now.Sub(begin) < until; now = now.Add(time.Minute) {
			mustReconcile(t, r, name)
		}
	}
	first := getNodePool(t, name).Status.VMs
	pass(40 * time.Minute)
	n, c := scaling(t, name)
	if vms := getNodePool(t, name).Status.VMs; n != 1 || len(first) != 1 || len(vms) != 1 || vms[0].Name != first[0].Name || !strings.Contains(c.Message, "1 pending pod(s) wait for 1 VM(s) that are on their way") {
		t.Fatalf("desiredReplicas = %d, VMs %+v, first %+v, condition %+v", n, vms, first, c)
	}
	// It never comes: another VM wouldn't have it either.
	pass(70 * time.Minute)
	if n, c = scaling(t, name); n != 1 || c.Status != "False" || !strings.Contains(c.Message, first[0].Name+" (example.com/gpu)") || strings.Contains(c.Message, "without a Kubernetes node") {
		t.Fatalf("desiredReplicas = %d, condition %+v", n, c)
	}
	// Now it does, and the scheduler places the pod.
	offerGPU(t, name, "1")
	removeNow(t, pod)
	pod = podOn(t, first[0].Name, name+"-runs", requesting("100m"))
	pass(80 * time.Minute)
	if n, c = scaling(t, name); n != 1 || c.Status != "True" {
		t.Errorf("desiredReplicas = %d, condition %+v", n, c)
	}
	// Without the pod, the node is empty and goes.
	removeNow(t, pod)
	pass(90 * time.Minute)
	if n, c = scaling(t, name); n != 0 {
		t.Errorf("desiredReplicas = %d, condition %+v; want the empty node to go", n, c)
	}
}

// While outdated VMs are replaced, no other one goes before the new one offers its GPU.
func TestExtendedResourcesReplace(t *testing.T) {
	s := startReplacing(t, "gpu-replace", 2, func(s *v1alpha1.VMNodePoolSpec) {
		s.Kubernetes = &v1alpha1.KubernetesNode{ExtendedResources: map[corev1.ResourceName]v1alpha1.ResourceCount{gpuResource: 1}}
	})
	offerGPU(t, s.name, "1")
	s.change()
	s.passes(20)
	if s.left() != 2 || !strings.Contains(s.says(), "doesn't offer example.com/gpu yet") {
		t.Fatalf("%d of the first VMs, %s", s.left(), s.says())
	}
	s.until("replaced", func() bool { offerGPU(t, s.name, "1"); return s.finished() })
}

func TestExtendedResourceNames(t *testing.T) {
	for name, ok := range map[corev1.ResourceName]bool{
		"nvidia.com/gpu": true, "gpu.intel.com/i915": true, "nvidia.com/mig-1g.5gb": true,
		"cpu": false, "hugepages-2Mi": false, "kubernetes.io/x": false, "node.kubernetes.io/x": false, "a/b/c": false, "UPPER.com/x": false, "/x": false,
	} {
		np := validVMNodePool("gpu-names", "x")
		np.Spec.Kubernetes = &v1alpha1.KubernetesNode{ExtendedResources: map[corev1.ResourceName]v1alpha1.ResourceCount{name: 1}}
		err := k8sClient.Create(context.Background(), np)
		if err == nil {
			_ = k8sClient.Delete(context.Background(), np)
		}
		if (err == nil) != ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	np := validVMNodePool("gpu-names", "x")
	np.Spec.Kubernetes = &v1alpha1.KubernetesNode{ExtendedResources: map[corev1.ResourceName]v1alpha1.ResourceCount{gpuResource: 0}}
	if err := k8sClient.Create(context.Background(), np); err == nil {
		t.Error("0 is accepted")
	}
}

// When the GPU never comes, a pod goes to another pool that says it has one. As long as it may
// still come, it doesn't.
func TestExtendedResourcesElsewhere(t *testing.T) {
	const name, other = "gpu-pool-a", "gpu-pool-b"
	pve, r := demandSetup(t, name, withGPU(1))
	begin := time.Now()
	now := begin
	r.Now = func() time.Time { return now }
	pod := pendingGPU(t, name, "1")
	defer removeNow(t, pod)
	for range 5 {
		mustReconcile(t, r, name)
	}
	joinNodes(t, name, 0)
	scalingPool(t, pve, other, withGPU(1))
	for ; now.Sub(begin) < 50*time.Minute; now = now.Add(2 * time.Minute) {
		mustReconcile(t, r, name)
		mustReconcile(t, r, other)
	}
	a, _ := scaling(t, name)
	if b, c := scaling(t, other); a != 1 || b != 0 {
		t.Fatalf("%d and %d VMs wanted, want 1 and 0; %+v", a, b, c)
	}
	for ; now.Sub(begin) < 70*time.Minute; now = now.Add(2 * time.Minute) {
		mustReconcile(t, r, name)
		mustReconcile(t, r, other)
	}
	if b, c := scaling(t, other); b != 1 {
		t.Errorf("%d VMs wanted in the other pool, want 1; %+v", b, c)
	}
}
