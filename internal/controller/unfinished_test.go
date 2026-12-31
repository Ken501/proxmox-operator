package controller

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// smallStorage makes growing a disk fail while there are more than most VMs of these tests. The
// pointer changes how many.
func smallStorage(pve *fakeProxmox, most *int) {
	pve.before = func(call string) {
		pve.err = nil
		n := 0
		for _, v := range pve.vms {
			if strings.HasPrefix(v.cfg["name"], "unfinished") {
				n++
			}
		}
		if strings.HasPrefix(call, "ResizeDisk") && n > *most {
			pve.err = errors.New("insufficient free space: 640 extents needed, but only 511 available")
		}
	}
}

// Two new VMs hold the space that each needs to grow. One makes way, so that the other one works,
// and that one is never touched again.
func TestUnfinishedVMMakesWay(t *testing.T) {
	const name = "unfinished"
	pve := newFakeProxmox()
	pve.instantClone = true
	most := 1
	smallStorage(pve, &most)
	r := newNodePoolReconciler(pve)
	now := time.Now()
	r.Now = func() time.Time { return now }
	np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	np.Spec.Replicas, np.Spec.VM.DiskSize = ptr(int32(3)), ptr(resource.MustParse("50Gi"))
	create(t, np)
	leaving := 0
	pass := func(until time.Duration) {
		for end := now.Add(until); now.Before(end); now = now.Add(maxRetry) { // passes that fail
			_ = reconcileOnce(t, r, name)
			n := 0
			for _, e := range getNodePool(t, name).Status.VMs {
				if e.Phase == v1alpha1.VMPhaseDeleting {
					n++
				}
			}
			leaving = max(leaving, n)
		}
	}
	pass(9 * time.Minute)
	first := getNodePool(t, name).Status.VMs
	if len(first) != 3 || leaving != 0 || slices.ContainsFunc(first, func(e v1alpha1.VMStatus) bool { return e.Phase != v1alpha1.VMPhaseFailed }) {
		t.Fatalf("after 9 minutes: %+v, want three that failed", first)
	}
	pass(12 * time.Minute)
	ready := func() (names []string) {
		for _, e := range getNodePool(t, name).Status.VMs {
			if e.Phase == v1alpha1.VMPhaseReady {
				names = append(names, e.Name)
			}
		}
		return names
	}
	up := ready()
	if len(up) != 1 || leaving != 1 {
		t.Fatalf("%v are Ready, and up to %d left at the same time; want 1 and 1: %+v", up, leaving, getNodePool(t, name).Status.VMs)
	}
	pass(2 * time.Hour)
	if again := ready(); !slices.Equal(again, up) {
		t.Errorf("Ready = %v, want still %v", again, up)
	}
	most = 3
	pass(30 * time.Minute)
	if n := len(ready()); n != 3 {
		t.Errorf("%d Ready once there is room, want 3", n)
	}
}

// For pending pods, it counts as a VM that couldn't be created, so they go to other pools.
func TestUnfinishedVMCounts(t *testing.T) {
	const name = "unfinished-pods"
	pve, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) {
		s.Replicas, s.VM.DiskSize = ptr(int32(0)), ptr(resource.MustParse("50Gi"))
	})
	most := 0
	smallStorage(pve, &most)
	now := time.Now()
	r.Now = func() time.Time { return now }
	defer removeNow(t, pending(t, name, 1, "1", 2*time.Minute)...)
	for end := now.Add(2 * time.Hour); now.Before(end); now = now.Add(20 * time.Second) {
		_ = reconcileOnce(t, r, name)
	}
	f := getNodePool(t, name).Status.CreateFailures
	if f == nil || f.Count < 3 || f.AvoidUntil == nil || !strings.Contains(f.Message, "couldn't be set up on") || !strings.Contains(f.Message, "insufficient free space") {
		t.Errorf("createFailures = %+v, want at least 3", f)
	}
}

// A VM that may have run stays, also when the status has forgotten that, whatever fails.
func TestUnfinishedVMThatRan(t *testing.T) {
	const name = "unfinished-ran"
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	now := time.Now()
	r.Now = func() time.Time { return now }
	np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	np.Spec.Replicas, np.Spec.VM.DiskSize = ptr(int32(1)), ptr(resource.MustParse("50Gi"))
	create(t, np)
	for range 6 {
		mustReconcile(t, r, name)
	}
	np = ptr(getNodePool(t, name))
	was := np.Status.VMs
	if len(was) != 1 || was[0].Phase != v1alpha1.VMPhaseReady {
		t.Fatalf("VMs = %+v", was)
	}
	np.Status.VMs = nil // such as after a backup was restored
	if err := k8sClient.Status().Update(context.Background(), np); err != nil {
		t.Fatal(err)
	}
	pve.mu.Lock()
	for _, v := range pve.vms {
		if !v.template {
			v.running = false
		}
	}
	pve.mu.Unlock()
	pve.before = func(call string) {
		pve.err = nil
		if strings.HasPrefix(call, "ResizeDisk") || strings.HasPrefix(call, "UpdateVMConfig") || strings.HasPrefix(call, "Power") {
			pve.err = errors.New("no space left")
		}
	}
	for end := now.Add(2 * time.Hour); now.Before(end); now = now.Add(time.Minute) {
		_ = reconcileOnce(t, r, name)
	}
	if vms := getNodePool(t, name).Status.VMs; len(vms) != 1 || vms[0].Name != was[0].Name || vms[0].Phase != v1alpha1.VMPhaseFailed {
		t.Errorf("VMs = %+v, want %s, which failed", vms, was[0].Name)
	}
}

// Proxmox gives the VMID of a deleted VM to the next one, which has its own ten minutes.
func TestUnfinishedVMWithOldID(t *testing.T) {
	const name = "unfinished-id"
	pve := newFakeProxmox()
	pve.instantClone = true
	most := 0
	smallStorage(pve, &most)
	r := newNodePoolReconciler(pve)
	now := time.Now()
	r.Now = func() time.Time { return now }
	np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	np.Spec.Replicas, np.Spec.VM.DiskSize = ptr(int32(1)), ptr(resource.MustParse("50Gi"))
	create(t, np)
	pass := func(replicas int32) []v1alpha1.VMStatus {
		np := getNodePool(t, name)
		np.Spec.Replicas = &replicas
		if err := k8sClient.Update(context.Background(), &np); err != nil {
			t.Fatal(err)
		}
		for range 9 {
			_ = reconcileOnce(t, r, name)
			now = now.Add(maxRetry)
		}
		return getNodePool(t, name).Status.VMs
	}
	first := pass(1)
	if left := pass(0); len(first) != 1 || len(left) != 0 {
		t.Fatalf("VMs = %+v, then %+v", first, left)
	}
	if second := pass(1); len(second) != 1 || second[0].VMID != first[0].VMID || second[0].Phase != v1alpha1.VMPhaseFailed {
		t.Errorf("VMs = %+v, want one with VMID %d that failed", second, first[0].VMID)
	}
}
