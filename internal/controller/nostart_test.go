package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// noStart is a node pool whose VMs fail to start while broken is true.
type noStart struct {
	t      *testing.T
	name   string
	pve    *fakeProxmox
	r      *VMNodePoolReconciler
	now    time.Time
	broken bool
}

func newNoStart(t *testing.T, name string, replicas int32) *noStart {
	s := &noStart{t: t, name: name, pve: newFakeProxmox(), now: time.Now(), broken: true}
	s.pve.instantClone = true
	s.pve.startExit = func(vmid int) string {
		if !s.broken {
			return "OK"
		}
		s.pve.vms[vmid].running = false
		return "start failed: QEMU exited with code 1"
	}
	s.r = newNodePoolReconciler(s.pve)
	s.r.Now = func() time.Time { return s.now }
	np := validVMNodePool(name, readyConfig(t, s.pve, name+"-config", nil).Name)
	np.Spec.Replicas = &replicas
	create(t, np)
	return s
}

// pass runs passes for a while, a minute apart, and returns the pool's VMs.
func (s *noStart) pass(d time.Duration) []v1alpha1.VMStatus {
	for end := s.now.Add(d); s.now.Before(end); s.now = s.now.Add(maxRetry) {
		_ = reconcileOnce(s.t, s.r, s.name)
	}
	return getNodePool(s.t, s.name).Status.VMs
}

func has(vms []v1alpha1.VMStatus, name string) bool {
	for _, e := range vms {
		if e.Name == name {
			return true
		}
	}
	return false
}

// VMs that can never start make way, one at a time, and count as failures.
func TestVMsThatNeverStart(t *testing.T) {
	s := newNoStart(t, "never-start", 2)
	first := s.pass(8 * time.Minute)
	if len(first) != 2 {
		t.Fatalf("VMs = %+v", first)
	}
	for _, e := range first {
		if e.Phase != v1alpha1.VMPhaseFailed || e.StartedAt != nil || !strings.Contains(e.Message, "for the first time: proxmox task failed: start failed") {
			t.Errorf("VM = %+v, want one that failed to start and has never run", e)
		}
	}
	later := s.pass(20 * time.Minute)
	if has(later, first[0].Name) || has(later, first[1].Name) {
		t.Errorf("VMs = %+v, want other ones than %s and %s", later, first[0].Name, first[1].Name)
	}
	if events := drainEvents(s.r); !strings.Contains(events, "couldn't be set up on") {
		t.Errorf("events = %q", events)
	}
	s.broken = false
	for _, e := range s.pass(30 * time.Minute) {
		if e.Phase != v1alpha1.VMPhaseReady {
			t.Errorf("VM = %+v, want it Ready once VMs start again", e)
		}
	}
}

// A VM that has run is kept, however long it can't start again.
func TestVMThatRanDoesNotStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost bool // the status is lost
		up   bool // it has reported an address
	}{{"ran-up", false, true}, {"ran-boot", false, false}, {"ran-lost", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newNoStart(t, tc.name, 1)
			s.broken, s.pve.agentDown = false, !tc.up
			vms := s.pass(5 * time.Minute)
			if len(vms) != 1 || vms[0].StartedAt == nil || len(vms[0].Addresses) > 0 != tc.up {
				t.Fatalf("VMs = %+v", vms)
			}
			if tc.lost {
				np := getNodePool(t, tc.name)
				np.Status.VMs = nil
				if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
					t.Fatal(err)
				}
			}
			s.broken = true
			s.pve.mu.Lock()
			s.pve.vms[int(vms[0].VMID)].running = false
			s.pve.mu.Unlock()
			if after := s.pass(time.Hour); len(after) != 1 || after[0].Name != vms[0].Name || after[0].Phase != v1alpha1.VMPhaseFailed || after[0].StartedAt == nil {
				t.Errorf("VMs = %+v, want %s, which failed", after, vms[0].Name)
			}
		})
	}
}

// Proxmox reports a failed start, but the VM runs: it is one that ran.
func TestFailedStartThatRuns(t *testing.T) {
	s := newNoStart(t, "start-runs", 1)
	s.pve.agentDown = true
	s.pve.startExit = func(int) string { return "got no worker upid" }
	vms := s.pass(5 * time.Minute)
	if len(vms) != 1 || vms[0].StartedAt == nil || vms[0].Phase != v1alpha1.VMPhaseStarting {
		t.Errorf("VMs = %+v, want one that is starting", vms)
	}
}
