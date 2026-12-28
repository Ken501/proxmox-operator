package controller

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// A VM keeps its size when the node pool gets another one, and its node joins with labels for
// the size that the VM has.
func TestVMKeepsItsSize(t *testing.T) {
	const name = "vm-size"
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	pool := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	pool.Spec.Replicas = ptr(int32(1))
	create(t, pool)
	for range 4 {
		mustReconcile(t, r, name)
	}
	np := getNodePool(t, name)
	old := np.Status.VMs[0].Name
	np.Spec.VM.Cores, np.Spec.Replicas = 4, ptr(int32(2))
	update(t, &np)
	for range 4 {
		mustReconcile(t, r, name)
	}
	np = getNodePool(t, name)

	hc := &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.HostConfigSpec{VMNodePoolRef: &v1alpha1.VMNodePoolReference{Name: name}}}
	in := &inputs{down: map[string]bool{}, keyless: map[string]bool{}}
	if err := hostConfigReconciler().poolHosts(context.Background(), hc, in); err != nil {
		t.Fatal(err)
	}
	if len(in.hosts) != 2 || len(np.Status.VMs) != 2 {
		t.Fatalf("%d hosts, %d VMs; want 2 of each", len(in.hosts), len(np.Status.VMs))
	}
	for i, e := range np.Status.VMs {
		cores, label := int32(4), "pvekit.dev/cpu=4,"
		if e.Name == old {
			cores, label = 2, "pvekit.dev/cpu=2,"
		}
		if e.Cores != cores || e.Memory == nil || e.Memory.String() != "2Gi" {
			t.Errorf("VM %d has %d cores and %v in the status, want %d and 2Gi", i, e.Cores, e.Memory, cores)
		}
		if got := in.hosts[i].Labels; !strings.Contains(got, label) || !strings.Contains(got, "pvekit.dev/memory=2048,") {
			t.Errorf("node of VM %d joins with %s, want %s", i, got, label)
		}
	}
}
