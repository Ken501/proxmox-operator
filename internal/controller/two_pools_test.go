package controller

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// sharingPools returns node pools that share a Proxmox cluster, each with its VMs Ready.
func sharingPools(t *testing.T, replicas int32, mutate func(*v1alpha1.CloudInitConfigSpec), names ...string) (*fakeProxmox, func(names ...string)) {
	t.Helper()
	pve, now := newFakeProxmox(), time.Now()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	r.Now, r.DrainTimeout = func() time.Time { return now }, time.Minute
	for _, name := range names {
		np := validVMNodePool(name, readyConfig(t, pve, name+"-config", mutate).Name)
		np.Spec.Replicas = &replicas
		create(t, np)
	}
	pass := func(names ...string) {
		for _, name := range names {
			_ = reconcileOnce(t, r, name)
			now = now.Add(time.Minute)
		}
	}
	for range 5 {
		pass(names...)
	}
	return pve, pass
}

// Another pool must not get the VMID of a VM that was just deleted before the VM's own pool has seen
// that it's gone: it would think that the VM still exists, and leave its node and its ISO.
func TestVMIDOfOtherPool(t *testing.T) {
	pve, pass := sharingPools(t, 1, nil, "vmid-a", "vmid-b")
	old := getNodePool(t, "vmid-b").Status.VMs[0]
	create(t, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: old.Name, Labels: map[string]string{nodePoolLabel: "vmid-b"}}})
	nodeReadyIs(t, old.Name, corev1.ConditionTrue)
	scaleTo(t, "vmid-b", 0)
	for range 10 {
		if pve.vms[int(old.VMID)] == nil {
			break
		}
		pass("vmid-b")
	}
	scaleTo(t, "vmid-a", 2)
	pass("vmid-a", "vmid-b")
	for range 3 {
		pass("vmid-a", "vmid-b")
	}
	if vms := getNodePool(t, "vmid-b").Status.VMs; len(vms) != 0 {
		t.Errorf("vmid-b still has %+v", vms)
	}
	if vms := getNodePool(t, "vmid-a").Status.VMs; len(vms) != 2 || len(pve.isos) != 2 {
		t.Errorf("vmid-a has %+v, with %d ISOs", vms, len(pve.isos))
	}
	if !nodeGone(t, old.Name) {
		t.Error("the node of the deleted VM is left")
	}
}

// A pool loses its status while a VM is cloned, and another VM gets the same address. Only one of
// them starts.
func TestStaticAddressTwice(t *testing.T) {
	pve, pass := sharingPools(t, 1, func(s *v1alpha1.CloudInitConfigSpec) { s.Network.IPv4 = ipv4("203.0.113.10-203.0.113.13") }, "twice-a", "twice-b")
	pve.instantClone = false
	scaleTo(t, "twice-b", 2)
	pass("twice-b")
	lost := getNodePool(t, "twice-b")
	lost.Status = v1alpha1.VMNodePoolStatus{}
	if err := k8sClient.Status().Update(context.Background(), &lost); err != nil {
		t.Fatal(err)
	}
	scaleTo(t, "twice-b", 1)
	pass("twice-b") // it only finds the first one again
	scaleTo(t, "twice-a", 2)
	pass("twice-a")
	pve.instantClone = true
	pve.completeClones()
	scaleTo(t, "twice-b", 2)
	for range 12 {
		pass("twice-a", "twice-b")
		running := map[string]int{}
		for _, v := range pve.vms {
			address, _ := recordedAddresses(v.cfg)
			if other := running[address]; v.running && address != "" && other != 0 {
				t.Fatalf("VMs %d and %d both run with %s", other, v.vmid, address)
			} else if v.running {
				running[address] = v.vmid
			}
		}
	}
	for _, name := range []string{"twice-a", "twice-b"} {
		vms := getNodePool(t, name).Status.VMs
		if len(vms) != 2 || slices.ContainsFunc(vms, func(e v1alpha1.VMStatus) bool { return e.Phase != v1alpha1.VMPhaseReady }) {
			t.Errorf("%s has %+v", name, vms)
		}
	}
	if len(pve.isos) != 4 {
		t.Errorf("%d ISOs for 4 VMs", len(pve.isos))
	}
}
