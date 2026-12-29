package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func vmsByNode(t *testing.T, name string) map[string]int {
	t.Helper()
	on := map[string]int{}
	for _, e := range getNodePool(t, name).Status.VMs {
		on[e.Node]++
	}
	return on
}

func TestMaxVMsPerNode(t *testing.T) {
	for name, tt := range map[string]struct {
		most     int32
		replicas int32
		where    v1alpha1.Placement
		change   func(*fakeProxmox)
		want     map[string]int
		message  string
	}{
		"one":     {most: 1, replicas: 7, want: map[string]int{"pve1": 1, "pve2": 1, "pve3": 1}, message: "pve3: it has 1 VM(s) of this pool"},
		"two":     {most: 2, replicas: 5, want: map[string]int{"pve1": 2, "pve2": 2, "pve3": 1}},
		"weights": {most: 2, replicas: 4, where: v1alpha1.Placement{Weights: map[string]v1alpha1.NodeWeight{"pve1": 100, "pve3": 0}}, want: map[string]int{"pve1": 2, "pve2": 2}},
		"last":    {most: 2, replicas: 5, where: v1alpha1.Placement{Weights: map[string]v1alpha1.NodeWeight{"pve3": 0}}, want: map[string]int{"pve1": 2, "pve2": 2, "pve3": 1}},
		"allowed": {most: 1, replicas: 2, where: v1alpha1.Placement{Nodes: []string{"pve2"}}, want: map[string]int{"pve2": 1}, message: "pve2: it has 1 VM(s)"},
		"offline": {most: 1, replicas: 3, change: func(f *fakeProxmox) { f.nodes[2].Status = "offline" }, want: map[string]int{"pve1": 1, "pve2": 1}, message: "pve1: it has 1 VM(s)"},
	} {
		t.Run(name, func(t *testing.T) {
			name := "pernode-" + name
			pve := newFakeProxmox()
			pve.instantClone = true
			if tt.change != nil {
				tt.change(pve)
			}
			cic := readyConfig(t, pve, name+"-config", nil)
			np := validVMNodePool(name, cic.Name)
			np.Spec.Replicas, np.Spec.Placement = ptr(tt.replicas), tt.where
			np.Spec.Placement.MaxVMsPerNode = ptr(tt.most)
			create(t, np)
			for range 12 { // each time as if by a replica that has just taken over
				mustReconcile(t, newNodePoolReconciler(pve), name)
			}
			on := vmsByNode(t, name)
			for _, node := range []string{"pve1", "pve2", "pve3"} {
				if on[node] != tt.want[node] {
					t.Errorf("VMs by node = %v, want %v", on, tt.want)
					break
				}
			}
			if tt.message != "" {
				got := getNodePool(t, name)
				expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonLimitReached)
				if m := readyMessage(got); !strings.Contains(m, tt.message) {
					t.Errorf("message = %q, want %q", m, tt.message)
				}
			}
		})
	}
}

// Lowering the limit keeps the VMs, and a VM moved in Proxmox counts where it is.
func TestMaxVMsPerNodeLowered(t *testing.T) {
	const name = "pernode-lowered"
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, name+"-config", nil)
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas, np.Spec.Placement.Nodes = ptr(int32(2)), []string{"pve1"}
	create(t, np)
	set := func(change func(*v1alpha1.VMNodePoolSpec)) {
		t.Helper()
		np := getNodePool(t, name)
		change(&np.Spec)
		if err := k8sClient.Update(context.Background(), &np); err != nil {
			t.Fatal(err)
		}
		for range 5 {
			mustReconcile(t, r, name)
		}
	}
	set(func(s *v1alpha1.VMNodePoolSpec) { s.Placement.MaxVMsPerNode = ptr(int32(2)) })
	set(func(s *v1alpha1.VMNodePoolSpec) { s.Placement.MaxVMsPerNode = ptr(int32(1)) })
	if on := vmsByNode(t, name); on["pve1"] != 2 {
		t.Fatalf("VMs by node = %v after lowering the limit, want both on pve1", on)
	}
	expectReady(t, getNodePool(t, name), metav1.ConditionTrue, v1alpha1.ReasonReady)

	// Moved by hand: pve2 is full now, and pve1 still is.
	id := int(getNodePool(t, name).Status.VMs[0].VMID)
	pve.mu.Lock()
	pve.vms[id].node = "pve2"
	pve.mu.Unlock()
	set(func(s *v1alpha1.VMNodePoolSpec) { s.Replicas, s.Placement.Nodes = ptr(int32(4)), nil })
	if on := vmsByNode(t, name); on["pve1"] != 1 || on["pve2"] != 1 || on["pve3"] != 1 {
		t.Errorf("VMs by node = %v, want one on each", on)
	}
}

func TestVMsOnCountsDeleting(t *testing.T) {
	np := &v1alpha1.VMNodePool{Status: v1alpha1.VMNodePoolStatus{VMs: []v1alpha1.VMStatus{{Node: "pve1", Phase: v1alpha1.VMPhaseDeleting}, {Node: "pve1", Phase: v1alpha1.VMPhaseCreating}, {Node: "pve2"}}}}
	np.Spec.Placement.MaxVMsPerNode = ptr(int32(2))
	p := &pass{nodePool: np, cic: &v1alpha1.CloudInitConfig{}}
	if p.noRoom(proxmox.Resource{Node: "pve1"}, surroundings{}, vmSize{2, 2048}) == "" || p.noRoom(proxmox.Resource{Node: "pve2"}, surroundings{}, vmSize{2, 2048}) != "" {
		t.Error("pve1 is full while a VM is being deleted, and pve2 has room")
	}
}

// Pods don't wait for VMs that the limit doesn't allow.
func TestMaxVMsPerNodePendingPods(t *testing.T) {
	const name = "pernode-pods"
	pve, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) { s.Placement.MaxVMsPerNode = ptr(int32(1)) })
	podOn(t, nodeOf(t, name, 0).Name, name+"-running", requesting("1500m"))
	pve.mu.Lock()
	pve.nodes[2].Status = "offline" // the first VM is on pve2
	pve.mu.Unlock()
	pods := pending(t, name, 3, "1500m", time.Minute)
	for range 4 {
		mustReconcile(t, r, name)
	}
	n, c := scaling(t, name)
	if n != 2 || c.Reason != v1alpha1.ReasonLimitReached {
		t.Errorf("desiredReplicas = %d, condition = %+v; want 2 and LimitReached", n, c)
	}
	pve.mu.Lock()
	pve.nodes[2].Status = "online"
	pve.mu.Unlock()
	for range 4 {
		mustReconcile(t, r, name)
	}
	if n, _ = scaling(t, name); n != 3 {
		t.Errorf("desiredReplicas = %d with pve3 back, want 3", n)
	}
	if on := vmsByNode(t, name); on["pve1"] != 1 || on["pve2"] != 1 || on["pve3"] != 1 {
		t.Errorf("VMs by node = %v, want one on each", on)
	}
	removeNow(t, pods...)
}
