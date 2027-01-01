package controller

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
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

// While the operator deletes a VM, its VMID can go to a VM of somebody else, or the VM itself can be
// moved out of the operator's pool. Only the second is for a person to delete.
func TestVMIDOfDeletedVM(t *testing.T) {
	for name, tt := range map[string]struct {
		refused, moved bool // whether Proxmox failed to destroy the VM, and whether it was moved
		byHand         bool
	}{
		"vmid-others":  {byHand: false},
		"vmid-moved":   {moved: true, byHand: true},
		"vmid-refused": {refused: true, moved: true, byHand: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newISOPool(t, name)
			s.r.DrainTimeout = time.Minute
			e := getNodePool(t, name).Status.VMs[0]
			joinNodes(t, name, time.Hour)
			s.now = s.now.Add(createTimeout)
			s.pve.busyDisks = tt.refused
			if tt.moved && !tt.refused {
				s.fail = "DeleteVM"
			}
			s.scale(0)
			for range 8 {
				s.pass(1)
				if vm := s.pve.vms[int(e.VMID)]; vm == nil {
					s.pve.vms[int(e.VMID)] = &fakeVM{vmid: int(e.VMID), node: e.Node, hidden: true, cfg: proxmox.VMConfig{"name": "others"}}
				} else if tt.moved && s.pve.count("DeleteVM") > 0 {
					vm.pool = "others"
				}
			}
			if vms := getNodePool(t, name).Status.VMs; len(vms) != 0 {
				t.Errorf("VMs = %+v", vms)
			}
			if events := drainEvents(s.r); strings.Contains(events, "VMOutsidePool") != tt.byHand {
				t.Errorf("to be deleted by hand: %t, want %t; events:\n%s", !tt.byHand, tt.byHand, events)
			}
			var node corev1.Node
			if err := k8sClient.Get(t.Context(), types.NamespacedName{Name: e.Name}, &node); apierrors.IsNotFound(err) == tt.byHand {
				t.Errorf("its Kubernetes node: %v", err)
			}
			if want := map[bool]int{true: 1, false: 0}[tt.byHand]; len(s.pve.isos) != want {
				t.Errorf("%d ISOs, want %d", len(s.pve.isos), want)
			}
			if vm := s.pve.vms[int(e.VMID)]; vm == nil {
				t.Error("the VM of somebody else was deleted")
			}
		})
	}
}
