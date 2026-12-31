package controller

import (
	"strings"
	"testing"
)

// A new VM gets the VMID of one that ran until a moment ago, and Proxmox still lists it as
// running. It is started as soon as any other new VM.
func TestReusedVMID(t *testing.T) {
	const name = "reused-vmid"
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	np.Spec.Replicas = ptr(int32(1))
	create(t, np)
	// up returns how many passes the VM needs until it is started, once it is cloned.
	up := func() (passes int, vmid int32) {
		mustReconcile(t, r, name)
		pve.completeClones()
		before := pve.count("Power")
		for passes = 1; passes < 10; passes++ {
			mustReconcile(t, r, name)
			e := getNodePool(t, name).Status.VMs[0]
			if strings.Contains(e.Message, "configured while running") {
				t.Errorf("message = %q, but it never ran", e.Message)
			}
			if pve.count("Power") > before {
				return passes, e.VMID
			}
		}
		t.Fatal("it is never started")
		return 0, 0
	}
	first, vmid := up()
	scale := func(n int32) {
		np := getNodePool(t, name)
		np.Spec.Replicas = &n
		if err := k8sClient.Update(t.Context(), &np); err != nil {
			t.Fatal(err)
		}
	}
	scale(0)
	for range 5 {
		mustReconcile(t, r, name)
	}
	scale(1)
	second, again := up()
	if again != vmid || second != first {
		t.Errorf("VMID %d is started after %d passes, and %d after %d; want the same", vmid, first, again, second)
	}
}
