package controller

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestPromisedMemory(t *testing.T) {
	const gib = 1 << 30
	pool := func(name string, vms ...v1alpha1.VMStatus) v1alpha1.VMNodePool {
		return v1alpha1.VMNodePool{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.VMNodePoolSpec{VM: v1alpha1.VMSpec{Memory: resource.MustParse("8Gi")}}, Status: v1alpha1.VMNodePoolStatus{VMs: vms}}
	}
	guest := func(id, used, given int, node string) proxmox.Resource {
		return proxmox.Resource{VMID: proxmox.Int(id), Node: node, Mem: proxmox.Int(used * gib), MaxMem: proxmox.Int(given * gib)}
	}
	ready, creating := v1alpha1.VMPhaseReady, v1alpha1.VMPhaseCreating
	for _, tt := range []struct {
		name   string
		own    v1alpha1.VMNodePool
		others []v1alpha1.VMNodePool
		guests []proxmox.Resource
		want   int64 // GiB on pve1
	}{
		{name: "no VMs", own: pool("a"), guests: []proxmox.Resource{guest(1, 1, 8, "pve1")}, want: 0},
		{name: "recorded, not in Proxmox yet", own: pool("a", v1alpha1.VMStatus{VMID: 1, Node: "pve1", Phase: creating}), want: 8},
		{name: "a clone that still has the template's memory", own: pool("a", v1alpha1.VMStatus{VMID: 1, Node: "pve1", Phase: creating}), guests: []proxmox.Resource{guest(1, 0, 2, "pve1")}, want: 8},
		{name: "running, uses a part", own: pool("a", v1alpha1.VMStatus{VMID: 1, Node: "pve1", Phase: ready}), guests: []proxmox.Resource{guest(1, 3, 8, "pve1")}, want: 5},
		{name: "uses more than it was given", own: pool("a", v1alpha1.VMStatus{VMID: 1, Node: "pve1", Phase: ready}), guests: []proxmox.Resource{guest(1, 9, 8, "pve1")}, want: 0},
		{name: "older VM of another size", own: pool("a", v1alpha1.VMStatus{VMID: 1, Node: "pve1", Phase: ready}), guests: []proxmox.Resource{guest(1, 1, 4, "pve1")}, want: 3},
		{name: "moved to another node", own: pool("a", v1alpha1.VMStatus{VMID: 1, Node: "pve1", Phase: ready}), guests: []proxmox.Resource{guest(1, 1, 8, "pve2")}, want: 0},
		{name: "another pool's", own: pool("a"), others: []v1alpha1.VMNodePool{pool("b", v1alpha1.VMStatus{VMID: 2, Node: "pve1", Phase: creating}, v1alpha1.VMStatus{VMID: 3, Node: "pve2", Phase: creating})}, want: 8},
	} {
		p := &pass{nodePool: &tt.own, guests: tt.guests}
		if got := p.promised("pve1", surroundings{pools: tt.others}); got != tt.want*gib {
			t.Errorf("%s: %d GiB, want %d", tt.name, got/gib, tt.want)
		}
	}
}

// The fake Proxmox has 24, 28 and 16 GiB free on pve1, pve2 and pve3.
func TestMinFreeMemory(t *testing.T) {
	for name, tt := range map[string]struct {
		keep, memory string
		replicas     int32
		where        v1alpha1.Placement
		change       func(*fakeProxmox)
		want         map[string]int
		wantMessage  string
	}{
		"unset":      {memory: "64Gi", replicas: 2, want: map[string]int{"pve1": 1, "pve2": 1}},
		"zero":       {keep: "0", memory: "10Gi", replicas: 6, want: map[string]int{"pve1": 2, "pve2": 2, "pve3": 1}, wantMessage: "pve3: 6Gi of memory left, 10Gi needed"},
		"reserve":    {keep: "8Gi", memory: "10Gi", replicas: 4, want: map[string]int{"pve1": 1, "pve2": 2}, wantMessage: "pve1: 14Gi of memory left, 18Gi needed"},
		"too-large":  {keep: "0", memory: "40Gi", replicas: 1, want: map[string]int{}, wantMessage: "pve2: 28Gi of memory left, 40Gi needed"},
		"weight":     {keep: "0", memory: "10Gi", replicas: 5, where: v1alpha1.Placement{Weights: map[string]v1alpha1.NodeWeight{"pve2": 0}}, want: map[string]int{"pve1": 2, "pve3": 1, "pve2": 2}},
		"other-node": {keep: "0", memory: "20Gi", replicas: 2, where: v1alpha1.Placement{Nodes: []string{"pve1"}}, want: map[string]int{"pve1": 1}, wantMessage: "pve1: 4Gi of memory left"},
		"unknown": {keep: "0", memory: "10Gi", replicas: 1, where: v1alpha1.Placement{Nodes: []string{"pve1"}}, change: func(f *fakeProxmox) { f.nodes[0].MaxMem, f.nodes[0].Mem = 0, 0 },
			want: map[string]int{}, wantMessage: "pve1: Proxmox doesn't say how much memory it has"},
		"storage": {memory: "4Gi", replicas: 2, change: func(f *fakeProxmox) { f.storages[1].Nodes = "pve3" }, want: map[string]int{"pve3": 2}},
		"no-storage": {memory: "4Gi", replicas: 1, where: v1alpha1.Placement{Nodes: []string{"pve1"}}, change: func(f *fakeProxmox) { f.storages[0].Nodes = "pve2,pve3" },
			want: map[string]int{}, wantMessage: "pve1: storage local isn't available there"},
		"offline": {keep: "0", memory: "10Gi", replicas: 2, change: func(f *fakeProxmox) { f.nodes[1].Status = "offline" }, want: map[string]int{"pve1": 1, "pve3": 1}},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.instantClone = true
			if tt.change != nil {
				tt.change(pve)
			}
			forgetVMs(t)
			cic := readyConfig(t, pve, "room-"+name+"-config", nil)
			np := validVMNodePool("room-"+name, cic.Name)
			np.Spec.Replicas, np.Spec.VM.Memory, np.Spec.Placement = ptr(tt.replicas), resource.MustParse(tt.memory), tt.where
			if tt.keep != "" {
				np.Spec.Placement.MinFreeMemory = ptr(resource.MustParse(tt.keep))
			}
			create(t, np)
			for range 12 { // each time as if by a replica that has just taken over
				mustReconcile(t, newNodePoolReconciler(pve), np.Name)
			}
			got, on := getNodePool(t, np.Name), map[string]int{}
			for _, e := range got.Status.VMs {
				on[e.Node]++
			}
			for _, node := range []string{"pve1", "pve2", "pve3"} {
				if on[node] != tt.want[node] {
					t.Errorf("VMs by node = %v, want %v", on, tt.want)
					break
				}
			}
			if tt.wantMessage != "" {
				expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonLimitReached)
				if m := readyMessage(got); !strings.Contains(m, tt.wantMessage) {
					t.Errorf("message = %q, want %q", m, tt.wantMessage)
				}
			}
		})
	}
}

// forgetVMs clears the VMs that earlier tests left in the status of their node pools. Their memory
// would count.
func forgetVMs(t *testing.T) {
	t.Helper()
	var pools v1alpha1.VMNodePoolList
	if err := k8sClient.List(context.Background(), &pools); err != nil {
		t.Fatal(err)
	}
	for i := range pools.Items {
		if np := &pools.Items[i]; len(np.Status.VMs) > 0 {
			np.Status.VMs = nil
			if err := k8sClient.Status().Update(context.Background(), np); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func readyMessage(np v1alpha1.VMNodePool) string {
	for _, c := range np.Status.Conditions {
		if c.Type == v1alpha1.ConditionReady {
			return c.Message
		}
	}
	return ""
}

// When memory is free again, the pool goes on by itself.
func TestMinFreeMemoryComesBack(t *testing.T) {
	const name = "room-back"
	forgetVMs(t)
	pve := newFakeProxmox()
	pve.instantClone = true
	for i := range pve.nodes {
		pve.nodes[i].Mem = pve.nodes[i].MaxMem
	}
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, name+"-config", nil)
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas, np.Spec.Placement.MinFreeMemory = ptr(int32(1)), ptr(resource.MustParse("1Gi"))
	create(t, np)
	for range 3 {
		mustReconcile(t, r, name)
	}
	if n := len(getNodePool(t, name).Status.VMs); n != 0 {
		t.Fatalf("%d VMs on full nodes", n)
	}
	pve.nodes[2].Mem = 0
	for range 3 {
		mustReconcile(t, r, name)
	}
	if vms := getNodePool(t, name).Status.VMs; len(vms) != 1 || vms[0].Node != "pve3" {
		t.Errorf("VMs = %+v, want one on pve3", vms)
	}
}

func TestMinFreeMemoryNegative(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "room-negative-config", nil)
	np := validVMNodePool("room-negative", cic.Name)
	np.Spec.Placement.MinFreeMemory = ptr(resource.MustParse("-1Gi"))
	create(t, np)
	mustReconcile(t, r, np.Name)
	expectReady(t, getNodePool(t, np.Name), metav1.ConditionFalse, v1alpha1.ReasonInvalidSpec)
}
