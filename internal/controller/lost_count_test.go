package controller

import (
	"fmt"
	"testing"
	"time"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// The status of a node pool that scales with the pods is lost, and with it how many VMs the pods
// needed. VMs that run pods stay, also one that is found later. The empty one goes as usual.
func TestLostStatusKeepsVMsOfPods(t *testing.T) {
	const name = "lost-count"
	pve, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) { s.Replicas = ptr(int32(3)) })
	now := time.Now()
	r.Now = func() time.Time { return now }
	r.DrainTimeout = time.Hour
	before := getNodePool(t, name).Status.VMs
	if len(before) != 3 {
		t.Fatalf("%d VMs", len(before))
	}
	for i := range 2 {
		defer removeNow(t, podOn(t, before[i].Name, fmt.Sprintf("%s-%d", name, i), requesting("1")))
	}
	scaleTo(t, name, 0)
	loseWholeStatus(t, name)
	late := pve.vms[int(before[0].VMID)]
	pool := late.pool
	late.pool = "" // somebody moves it back only later
	mustReconcile(t, r, name)
	late.pool = pool
	for range 2 {
		mustReconcile(t, r, name)
	}
	if got := getNodePool(t, name).Status; len(activeVMs(got.VMs)) != 3 || got.DesiredReplicas != 3 {
		t.Fatalf("%d VMs wanted: %+v", got.DesiredReplicas, got.VMs)
	}
	for range 40 {
		now = now.Add(time.Minute)
		mustReconcile(t, r, name)
	}
	got := getNodePool(t, name).Status
	if len(got.VMs) != 2 || got.DesiredReplicas != 2 || !has(got.VMs, before[0].Name) || !has(got.VMs, before[1].Name) {
		t.Errorf("%d VMs wanted: %+v", got.DesiredReplicas, got.VMs)
	}
}
