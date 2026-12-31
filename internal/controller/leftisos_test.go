package controller

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// isoPool is a node pool with one VM that is Ready. Calls that start with fail get err.
type isoPool struct {
	t    *testing.T
	name string
	pve  *fakeProxmox
	r    *VMNodePoolReconciler
	now  time.Time
	fail string
	err  error
}

func newISOPool(t *testing.T, name string, vmNames ...string) *isoPool {
	s := &isoPool{t: t, name: name, pve: newFakeProxmox(), now: time.Now(), err: &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}}
	s.pve.instantClone = true
	s.pve.before = func(call string) {
		s.pve.err = nil
		if s.fail != "" && strings.HasPrefix(call, s.fail) {
			s.pve.err = s.err
		}
	}
	s.r = newNodePoolReconciler(s.pve)
	s.r.Now, s.r.ResyncPeriod = func() time.Time { return s.now }, 5*time.Minute
	np := validVMNodePool(name, readyConfig(t, s.pve, name+"-config", nil).Name)
	np.Spec.Replicas, np.Spec.VMNames = ptr(int32(1)), vmNames
	create(t, np)
	s.pass(5)
	if vms := getNodePool(t, name).Status.VMs; len(vms) != 1 || vms[0].Phase != v1alpha1.VMPhaseReady || len(s.pve.isos) != 1 {
		t.Fatalf("VMs = %+v, with %d ISOs", vms, len(s.pve.isos))
	}
	return s
}

func (s *isoPool) pass(n int) {
	for range n {
		_ = reconcileOnce(s.t, s.r, s.name)
		s.now = s.now.Add(time.Minute)
	}
}

func (s *isoPool) scale(n int32) {
	np := getNodePool(s.t, s.name)
	np.Spec.Replicas = &n
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		s.t.Fatal(err)
	}
}

func (s *isoPool) expect(what string, isos int) {
	s.t.Helper()
	if len(s.pve.isos) != isos {
		s.t.Errorf("%s: %d ISOs, want %d", what, len(s.pve.isos), isos)
	}
}

func TestLeftISO(t *testing.T) {
	s := newISOPool(t, "left-iso")
	s.fail = "DeleteVolume"
	s.scale(0)
	s.pass(8)
	s.expect("while Proxmox doesn't answer", 1)
	if res, err := s.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: s.name}}); err != nil || res.RequeueAfter > leftISORetry {
		t.Errorf("the next pass comes after %s, %v", res.RequeueAfter, err)
	}
	s.fail = ""
	s.pass(1)
	s.expect("once it does", 0)
	tries := s.pve.count("DeleteVolume")
	s.pass(3)
	if n := s.pve.count("DeleteVolume"); n != tries {
		t.Errorf("deleted %d more times", n-tries)
	}
}

// Trying again makes no sense without the permission, or after a day.
func TestLeftISOGivesUp(t *testing.T) {
	for name, tt := range map[string]struct {
		status int
		wait   time.Duration
		most   int
	}{"iso-forbidden": {http.StatusForbidden, 0, 1}, "iso-day": {596, leftISOPatience, 10}} {
		t.Run(name, func(t *testing.T) {
			s := newISOPool(t, name)
			s.fail, s.err = "DeleteVolume", &proxmox.APIError{StatusCode: tt.status, Message: "no"}
			s.scale(0)
			s.pass(8)
			s.now = s.now.Add(tt.wait)
			s.pass(10)
			if n := s.pve.count("DeleteVolume"); n == 0 || n > tt.most {
				t.Errorf("tried %d times, want at most %d", n, tt.most)
			}
		})
	}
}

// A new VM with the same name has its own ISO in the same place.
func TestLeftISOOfSameName(t *testing.T) {
	s := newISOPool(t, "iso-name", "iso-name-a")
	s.fail = "DeleteVolume"
	s.scale(0)
	s.pass(8)
	s.expect("the old VM's", 1)
	s.scale(1)
	s.pass(6) // it uploads its own
	s.fail = ""
	s.pass(3)
	s.expect("the new VM's", 1)
	if vms := getNodePool(t, s.name).Status.VMs; len(vms) != 1 || vms[0].Name != "iso-name-a" || vms[0].Phase != v1alpha1.VMPhaseReady {
		t.Errorf("VMs = %+v", vms)
	}
}

// A node pool that is deleted waits for the ISO, but not forever.
func TestLeftISOOfDeletedPool(t *testing.T) {
	for name, answers := range map[string]bool{"iso-pool-a": true, "iso-pool-b": false} {
		t.Run(name, func(t *testing.T) {
			s := newISOPool(t, name)
			s.fail = "DeleteVolume"
			if err := k8sClient.Delete(context.Background(), ptr(getNodePool(t, name))); err != nil {
				t.Fatal(err)
			}
			s.pass(6)
			getNodePool(t, name) // it waits
			if answers {
				s.fail = ""
				s.pass(1)
				s.expect("after the answer", 0)
			} else {
				s.pass(12)
			}
			var np v1alpha1.VMNodePool
			if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &np); !apierrors.IsNotFound(err) {
				t.Errorf("the node pool is still there: %v", err)
			}
		})
	}
}

// A VM is gone, and Proxmox doesn't say whether its VMID is free: the VM isn't forgotten meanwhile.
func TestVanishedVMWithoutAnswer(t *testing.T) {
	s := newISOPool(t, "iso-vanished")
	old := getNodePool(t, s.name).Status.VMs[0]
	delete(s.pve.vms, int(old.VMID))
	s.fail = "VMIDFree"
	s.pass(3)
	if vms := getNodePool(t, s.name).Status.VMs; !has(vms, old.Name) {
		t.Errorf("VMs = %+v, want %s among them", vms, old.Name)
	}
	s.fail = ""
	s.pass(6)
	s.expect("after the answer", 1)
	if vms := getNodePool(t, s.name).Status.VMs; has(vms, old.Name) || len(vms) != 1 {
		t.Errorf("VMs = %+v, want another one", vms)
	}
}

// Someone deletes a VM while the operator still sets it up.
func TestISOOfVMDeletedDuringSetup(t *testing.T) {
	s := newISOPool(t, "iso-setup")
	s.scale(0)
	s.pass(6)
	s.expect("without VMs", 0)
	s.fail = "UpdateVMConfig" // after the upload, attaching the ISO fails
	s.scale(1)
	s.pve.before = func(call string) {
		s.pve.err = nil
		if s.fail != "" && strings.Contains(call, "ide2=") {
			s.pve.err = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		}
	}
	s.pass(3)
	s.expect("after the upload", 1)
	for id, v := range s.pve.vms {
		if !v.template && id != 100 {
			delete(s.pve.vms, id)
		}
	}
	s.scale(0)
	s.pass(8)
	s.expect("after the VM was deleted", 0)
}
