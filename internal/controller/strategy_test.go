package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// The fake Proxmox has 24, 28 and 16 GiB free on pve1, pve2 and pve3.
func TestPlacementStrategies(t *testing.T) {
	type weights = map[string]v1alpha1.NodeWeight
	cpu := func(load ...float64) func(*fakeProxmox) {
		return func(f *fakeProxmox) {
			for i := range f.nodes {
				f.nodes[i].MaxCPU, f.nodes[i].CPU = 16, proxmox.Float(load[i])
			}
		}
	}
	for name, tt := range map[string]struct {
		where    v1alpha1.Placement
		memory   string
		replicas int32
		change   func(*fakeProxmox)
		want     map[string]int
		message  string
	}{
		"spread":        {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementSpread}, memory: "2Gi", replicas: 6, want: map[string]int{"pve1": 2, "pve2": 2, "pve3": 2}},
		"pack":          {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementPack}, memory: "8Gi", replicas: 3, want: map[string]int{"pve2": 3}},
		"pack-next":     {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementPack}, memory: "8Gi", replicas: 5, want: map[string]int{"pve2": 3, "pve1": 2}},
		"pack-full":     {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementPack}, memory: "8Gi", replicas: 10, want: map[string]int{"pve2": 3, "pve1": 3, "pve3": 2}, message: "pve3: 0 of memory left, 8Gi needed (8Gi for the VM)"},
		"pack-limit":    {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementPack, MaxVMsPerNode: ptr(int32(2))}, memory: "2Gi", replicas: 5, want: map[string]int{"pve2": 2, "pve1": 2, "pve3": 1}},
		"pack-reserve":  {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementPack, MinFreeMemory: ptr(resource.MustParse("10Gi"))}, memory: "8Gi", replicas: 3, want: map[string]int{"pve2": 2, "pve1": 1}},
		"pack-weights":  {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementPack, Weights: weights{"pve3": 5, "pve2": 0}}, memory: "8Gi", replicas: 6, want: map[string]int{"pve3": 2, "pve1": 3, "pve2": 1}},
		"pack-offline":  {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementPack}, memory: "8Gi", replicas: 2, change: func(f *fakeProxmox) { f.nodes[1].Status = "offline" }, want: map[string]int{"pve1": 2}},
		"memory":        {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementMostFreeMemory}, memory: "4Gi", replicas: 4, want: map[string]int{"pve2": 2, "pve1": 2}},
		"memory-weight": {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementMostFreeMemory, Weights: weights{"pve3": 3}}, memory: "4Gi", replicas: 2, want: map[string]int{"pve3": 2}},
		"memory-full":   {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementMostFreeMemory}, memory: "40Gi", replicas: 3, want: map[string]int{"pve1": 1, "pve2": 1, "pve3": 1}},
		"cpu":           {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementMostFreeCPU}, memory: "2Gi", replicas: 1, change: cpu(0.5, 0.9, 0.1), want: map[string]int{"pve3": 1}},
		"cpu-unknown":   {where: v1alpha1.Placement{Strategy: v1alpha1.PlacementMostFreeCPU}, memory: "2Gi", replicas: 3, want: map[string]int{"pve1": 1, "pve2": 1, "pve3": 1}},
	} {
		t.Run(name, func(t *testing.T) {
			name := "strategy-" + name
			forgetVMs(t)
			pve := newFakeProxmox()
			pve.instantClone = true
			if tt.change != nil {
				tt.change(pve)
			}
			cic := readyConfig(t, pve, name+"-config", nil)
			np := validVMNodePool(name, cic.Name)
			np.Spec.Replicas, np.Spec.Placement, np.Spec.VM.Memory = ptr(tt.replicas), tt.where, resource.MustParse(tt.memory)
			create(t, np)
			for range 20 { // each time as if by a replica that has just taken over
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

// VMs that aren't up yet count with their cores, so that many at once don't go to one node.
func TestMostFreeCPUAtOnce(t *testing.T) {
	np := &v1alpha1.VMNodePool{Spec: v1alpha1.VMNodePoolSpec{VM: v1alpha1.VMSpec{Cores: 4}, Placement: v1alpha1.Placement{Strategy: v1alpha1.PlacementMostFreeCPU}}}
	nodes := []proxmox.Resource{{Node: "pve1", Status: "online", MaxCPU: 16, CPU: 0.5}, {Node: "pve2", Status: "online", MaxCPU: 16, CPU: 0.25}, {Node: "pve3", Status: "online", MaxCPU: 32, CPU: 0.5}}
	other := v1alpha1.VMNodePool{Spec: v1alpha1.VMNodePoolSpec{VM: v1alpha1.VMSpec{Cores: 8}}, Status: v1alpha1.VMNodePoolStatus{VMs: []v1alpha1.VMStatus{
		{Node: "pve3", Phase: v1alpha1.VMPhaseStarting}, {Node: "pve2", Phase: v1alpha1.VMPhaseReady},
	}}}
	p := &pass{nodePool: np}
	var got []string
	for range 4 { // 8, 12 and 8 cores are left at first
		node, err := pickNode(nodes, np.Spec.Placement, np.Status.VMs, nil, p.left(nodes, surroundings{pools: []v1alpha1.VMNodePool{other}}))
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, node)
		np.Status.VMs = append(np.Status.VMs, v1alpha1.VMStatus{Node: node, Phase: v1alpha1.VMPhaseCreating})
	}
	if s := strings.Join(got, " "); s != "pve2 pve1 pve3 pve2" {
		t.Errorf("order = %s", s)
	}
}

// Pack empties the Proxmox node with the fewest VMs, Spread deletes the newest VMs.
func TestPlacementStrategyShrinks(t *testing.T) {
	for strategy, want := range map[v1alpha1.PlacementStrategy]map[string]int{
		v1alpha1.PlacementPack: {"pve1": 3}, "": {"pve1": 1, "pve2": 1, "pve3": 1},
	} {
		name := "shrink-" + strings.ToLower(string(strategy)) + "x"
		forgetVMs(t)
		pve := newFakeProxmox()
		pve.instantClone = true
		cic := readyConfig(t, pve, name+"-config", nil)
		np := validVMNodePool(name, cic.Name)
		np.Spec.Replicas = ptr(int32(0))
		create(t, np)
		now := time.Now()
		set := func(replicas int32, nodes ...string) {
			t.Helper()
			now = now.Add(time.Minute) // so that the newest are known
			np := getNodePool(t, name)
			np.Spec.Replicas, np.Spec.Placement = ptr(replicas), v1alpha1.Placement{Nodes: nodes, Strategy: strategy}
			if err := k8sClient.Update(context.Background(), &np); err != nil {
				t.Fatal(err)
			}
			for range 8 {
				r := newNodePoolReconciler(pve)
				r.Now = func() time.Time { return now }
				mustReconcile(t, r, name)
			}
		}
		if strategy == "" {
			set(3)
		} else {
			set(3, "pve1") // three on pve1, then one each on the others
			set(4, "pve2")
		}
		set(5, "pve3")
		set(3)
		on := vmsByNode(t, name)
		for _, node := range []string{"pve1", "pve2", "pve3"} {
			if on[node] != want[node] {
				t.Errorf("%q: VMs by node = %v, want %v", strategy, on, want)
				break
			}
		}
	}
}

func TestPlacementStrategyInvalid(t *testing.T) {
	np := validVMNodePool("strategy-invalid", "none")
	np.Spec.Placement.Strategy = "Random"
	if err := k8sClient.Create(context.Background(), np); err == nil {
		t.Error("an unknown strategy is accepted")
		_ = k8sClient.Delete(context.Background(), np)
	}
}
