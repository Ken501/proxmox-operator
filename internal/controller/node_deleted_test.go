package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// hostIs records what a HostConfig has done to the VMs of its node pool.
func hostIs(t *testing.T, name string, state v1alpha1.HostState, last time.Time) {
	t.Helper()
	hc := getHostConfig(t, name)
	hc.Status.Hosts = nil
	for _, e := range getNodePool(t, name).Status.VMs {
		hc.Status.Hosts = append(hc.Status.Hosts, v1alpha1.HostStatus{Name: e.Name, Address: "192.0.2.1", State: state, LastRunTime: ptr(metav1.NewTime(last))})
	}
	if err := k8sClient.Status().Update(context.Background(), hc); err != nil {
		t.Fatal(err)
	}
}

// When somebody deletes the node of a VM that has joined, the VM doesn't come back by itself: pods
// get another one. One that hasn't joined yet is still on its way.
func TestPodsWhenNodeDeleted(t *testing.T) {
	for name, tt := range map[string]struct {
		state v1alpha1.HostState
		age   time.Duration // of the VM
		want  int32
	}{
		"joined":     {v1alpha1.HostConfigured, time.Hour, 2},
		"earlier-vm": {v1alpha1.HostConfigured, -time.Minute, 1}, // that had the same name
		"failed":     {v1alpha1.HostFailed, time.Hour, 1},
		"running":    {v1alpha1.HostRunning, time.Hour, 1},
	} {
		t.Run(name, func(t *testing.T) {
			pool := "node-deleted-" + name
			_, r := demandSetup(t, pool, nil)
			begin := time.Now()
			now := begin
			r.Now = func() time.Time { return now }
			vms := getNodePool(t, pool).Status.VMs
			if len(vms) != 1 || vms[0].Phase != v1alpha1.VMPhaseReady {
				t.Fatalf("VMs = %+v", vms)
			}
			np := getNodePool(t, pool)
			np.Status.VMs[0].CreatedAt = ptr(metav1.NewTime(begin.Add(-tt.age)))
			if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
				t.Fatal(err)
			}
			hostIs(t, pool, tt.state, begin)
			if err := k8sClient.Delete(context.Background(), getNode(t, vms[0].Name)); err != nil {
				t.Fatal(err)
			}
			pod := pending(t, pool+"-b", 1, "500m", time.Minute)
			defer removeNow(t, pod...)
			now = begin.Add(nodeLost - time.Minute)
			mustReconcile(t, r, pool)
			if n, c := scaling(t, pool); n != 1 || !strings.Contains(c.Message, "wait for 1 VM(s) that are on their way") {
				t.Errorf("after 4 minutes: desiredReplicas = %d, condition = %+v", n, c)
			}
			now = begin.Add(nodeLost + time.Minute)
			mustReconcile(t, r, pool)
			if n, c := scaling(t, pool); n != tt.want {
				t.Errorf("after 6 minutes: desiredReplicas = %d, want %d; condition = %+v", n, tt.want, c)
			}
			for range 5 {
				now = now.Add(30 * time.Second)
				mustReconcile(t, r, pool)
			}
			if vms := getNodePool(t, pool).Status.VMs; len(vms) != int(tt.want) {
				t.Errorf("%d VMs, want %d", len(vms), tt.want)
			}
		})
	}
}
