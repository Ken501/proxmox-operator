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

// With repair, a VM whose node was deleted is restarted, which lets its kubelet register again. If
// that doesn't help, it is replaced. One that never joined is up to its HostConfig.
func TestRepairNodeDeleted(t *testing.T) {
	for name, tt := range map[string]struct {
		state          v1alpha1.HostState
		k3s, comesBack bool
		restarts, gone int
	}{
		"back":  {v1alpha1.HostConfigured, false, true, 1, 0},
		"stays": {v1alpha1.HostConfigured, false, false, 1, 1},
		"k3s":   {v1alpha1.HostConfigured, true, false, 0, 1}, // whose agent can't come back
		"never": {v1alpha1.HostFailed, false, false, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := startRepairing(t, "repair-gone-"+name, 1, nil)
			hc := &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: s.name}, Spec: v1alpha1.HostConfigSpec{
				VMNodePoolRef: &v1alpha1.VMNodePoolReference{Name: s.name},
				SSH:           v1alpha1.SSHSpec{User: "me", PrivateKeySecretRef: v1alpha1.SSHKeyReference{Name: "none"}},
				KubeadmJoin:   &v1alpha1.KubeadmJoin{},
			}}
			if tt.k3s {
				hc.Spec.KubeadmJoin, hc.Spec.K3sJoin = nil, &v1alpha1.K3sJoin{ServerURL: "https://192.0.2.1:6443"}
			}
			create(t, hc)
			hostIs(t, s.name, tt.state, s.now)
			s.passes(4)
			s.expect("with its node", 0, 0)
			if err := k8sClient.Delete(context.Background(), getNode(t, s.first[0])); err != nil {
				t.Fatal(err)
			}
			s.joins = false
			s.passes(19)
			s.expect("for 9 minutes", 0, 0)
			if got := s.repairs(); tt.state == v1alpha1.HostConfigured && !strings.Contains(got, "its Kubernetes node was deleted, for less than 10m0s") {
				t.Errorf("condition = %q", got)
			}
			s.passes(4)
			if !tt.k3s {
				s.expect("for 11 minutes", tt.restarts, 0)
			}
			s.joins = tt.comesBack
			s.passes(30)
			s.joins = true
			s.expect("15 minutes later", tt.restarts+tt.gone, tt.gone) // one that goes is shut down as well
			s.passes(10)
			if got := s.repairs(); got != "False Healthy: all VMs are healthy" {
				t.Errorf("condition = %q", got)
			}
		})
	}
}
