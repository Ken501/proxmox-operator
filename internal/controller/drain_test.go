package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// drainSetup returns a node pool with one Ready VM and the VM's Ready Kubernetes node.
func drainSetup(t *testing.T, name string) (*fakeProxmox, *VMNodePoolReconciler, *corev1.Node) {
	t.Helper()
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	r.Reader, r.DrainTimeout = k8sClient, DefaultDrainTimeout
	cic := readyConfig(t, pve, name+"-config", nil)
	nodePool := validVMNodePool(name, cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, name)
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
		Name:   getNodePool(t, name).Status.VMs[0].Name,
		Labels: map[string]string{nodePoolLabel: name},
	}}
	create(t, node)
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if err := k8sClient.Status().Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	return pve, r, node
}

func podOn(t *testing.T, node, name string, mutate func(*corev1.Pod)) *corev1.Pod {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: map[string]string{"app": name}},
		Spec:       corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Image: "x"}}},
	}
	if mutate != nil {
		mutate(pod)
	}
	create(t, pod)
	return pod
}

func scaleTo(t *testing.T, name string, n int32) {
	t.Helper()
	np := getNodePool(t, name)
	np.Spec.Replicas = ptr(n)
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
}

func nodeGone(t *testing.T, name string) bool {
	t.Helper()
	err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &corev1.Node{})
	if client.IgnoreNotFound(err) != nil {
		t.Fatal(err)
	}
	return apierrors.IsNotFound(err)
}

func TestDrain(t *testing.T) {
	ctx := context.Background()
	pve, r, node := drainSetup(t, "drain")
	app := podOn(t, node.Name, "drain-app", nil)
	guarded := podOn(t, node.Name, "drain-guarded", nil)
	daemon := podOn(t, node.Name, "drain-daemon", func(p *corev1.Pod) {
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "d", UID: "1", Controller: ptr(true)}}
	})
	guarded.Status.Phase = corev1.PodRunning // the budget ignores Pending pods
	if err := k8sClient.Status().Update(ctx, guarded); err != nil {
		t.Fatal(err)
	}
	// Without its controller, a PodDisruptionBudget allows no disruption.
	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "drain-guarded"},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable: ptr(intstr.FromInt32(1)),
			Selector:     &metav1.LabelSelector{MatchLabels: guarded.Labels},
		},
	}
	create(t, pdb)

	scaleTo(t, "drain", 0)
	mustReconcile(t, r, "drain")
	vm := getNodePool(t, "drain").Status.VMs[0]
	if !strings.Contains(vm.Message, "2 pods left") || !strings.Contains(vm.Message, "holds default/drain-guarded") {
		t.Errorf("message = %q", vm.Message)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(node), node); err != nil || !node.Spec.Unschedulable {
		t.Errorf("node cordoned = %v (%v)", node.Spec.Unschedulable, err)
	}
	if n := pve.count("Power"); n != 1 {
		t.Fatalf("the VM was powered off while pods are left (%d power changes)", n)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil || app.DeletionTimestamp == nil {
		t.Errorf("app wasn't evicted: %v", err)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(daemon), daemon); err != nil || daemon.DeletionTimestamp != nil {
		t.Errorf("the DaemonSet's pod was evicted: %v", err)
	}

	// The pods leave: the VM and its node go.
	for _, p := range []*corev1.Pod{app, guarded} {
		if err := k8sClient.Delete(ctx, p, client.GracePeriodSeconds(0)); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		mustReconcile(t, r, "drain")
	}
	if np := getNodePool(t, "drain"); len(np.Status.VMs) != 0 || !nodeGone(t, node.Name) {
		t.Errorf("VMs = %+v, node gone = %v", np.Status.VMs, nodeGone(t, node.Name))
	}
}

func TestDrainTimeout(t *testing.T) {
	_, r, node := drainSetup(t, "drain-timeout")
	podOn(t, node.Name, "drain-timeout-app", nil) // no kubelet: it never leaves
	scaleTo(t, "drain-timeout", 0)
	mustReconcile(t, r, "drain-timeout")
	if n := len(getNodePool(t, "drain-timeout").Status.VMs); n != 1 {
		t.Fatalf("%d VMs while draining, want 1", n)
	}
	r.Now = func() time.Time { return time.Now().Add(DefaultDrainTimeout + time.Minute) }
	for range 3 {
		mustReconcile(t, r, "drain-timeout")
	}
	if np := getNodePool(t, "drain-timeout"); len(np.Status.VMs) != 0 || !nodeGone(t, node.Name) {
		t.Errorf("VMs = %+v after the timeout, node gone = %v", np.Status.VMs, nodeGone(t, node.Name))
	}
}

// Another machine's node with the VM's name is left alone, and so are all nodes when
// draining is off.
func TestDrainLeavesOtherNodes(t *testing.T) {
	for _, tc := range []struct {
		name, label string
		timeout     time.Duration
	}{
		{"drain-foreign", "", DefaultDrainTimeout},
		{"drain-off", "drain-off", 0},
	} {
		_, r, node := drainSetup(t, tc.name)
		r.DrainTimeout = tc.timeout
		node.Labels = map[string]string{nodePoolLabel: tc.label}
		if err := k8sClient.Update(context.Background(), node); err != nil {
			t.Fatal(err)
		}
		podOn(t, node.Name, tc.name, nil)
		scaleTo(t, tc.name, 0)
		for range 3 {
			mustReconcile(t, r, tc.name)
		}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(node), node); err != nil || node.Spec.Unschedulable {
			t.Errorf("%s: node changed: unschedulable %v, %v", tc.name, node.Spec.Unschedulable, err)
		}
		if n := len(getNodePool(t, tc.name).Status.VMs); n != 0 {
			t.Errorf("%s: %d VMs left", tc.name, n)
		}
	}
}

// The node of a VM someone deleted in Proxmox goes too.
func TestNodeOfDisappearedVM(t *testing.T) {
	pve, r, node := drainSetup(t, "drain-gone")
	for id, v := range pve.vms {
		if v.pool == testPool && !v.template {
			delete(pve.vms, id)
		}
	}
	mustReconcile(t, r, "drain-gone")
	if !nodeGone(t, node.Name) {
		t.Error("the node is still there")
	}
}
