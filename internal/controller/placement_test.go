package controller

import (
	"context"
	"maps"
	"testing"
	"time"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestNodeWeights(t *testing.T) {
	const gib = 1 << 30
	nodes := func(offline ...string) []proxmox.Resource {
		list := []proxmox.Resource{
			{Node: "pve1", Status: "online", MaxMem: 64 * gib, Mem: 40 * gib},
			{Node: "pve2", Status: "online", MaxMem: 64 * gib, Mem: 10 * gib},
			{Node: "pve3", Status: "online", MaxMem: 64 * gib, Mem: 20 * gib},
		}
		for i := range list {
			for _, name := range offline {
				if list[i].Node == name {
					list[i].Status = "offline"
				}
			}
		}
		return list
	}
	type weights = map[string]v1alpha1.NodeWeight
	for _, tt := range []struct {
		name    string
		nodes   []proxmox.Resource
		where   v1alpha1.Placement
		failed  map[string]time.Time
		vms     int
		want    map[string]int
		wantErr bool
	}{
		{name: "none: spread evenly", nodes: nodes(), vms: 6, want: map[string]int{"pve1": 2, "pve2": 2, "pve3": 2}},
		{name: "all the same: as without", nodes: nodes(), where: v1alpha1.Placement{Weights: weights{"pve1": 7, "pve2": 7, "pve3": 7}}, vms: 6, want: map[string]int{"pve1": 2, "pve2": 2, "pve3": 2}},
		{name: "none: most free memory first", nodes: nodes(), vms: 1, want: map[string]int{"pve2": 1}},
		{name: "3 to 1 to 1", nodes: nodes(), where: v1alpha1.Placement{Weights: weights{"pve1": 3}}, vms: 10, want: map[string]int{"pve1": 6, "pve2": 2, "pve3": 2}},
		{name: "the preferred one first", nodes: nodes(), where: v1alpha1.Placement{Weights: weights{"pve1": 3}}, vms: 1, want: map[string]int{"pve1": 1}},
		{name: "0: never while others are there", nodes: nodes(), where: v1alpha1.Placement{Weights: weights{"pve2": 0}}, vms: 8, want: map[string]int{"pve1": 4, "pve3": 4}},
		{name: "0: when the others are offline", nodes: nodes("pve1", "pve3"), where: v1alpha1.Placement{Weights: weights{"pve2": 0}}, vms: 2, want: map[string]int{"pve2": 2}},
		{name: "0: when creating VMs fails on the others", nodes: nodes(), where: v1alpha1.Placement{Weights: weights{"pve2": 0}}, failed: map[string]time.Time{"pve1": time.Now(), "pve3": time.Now()}, vms: 2, want: map[string]int{"pve2": 2}},
		{name: "0 for all: spread evenly", nodes: nodes(), where: v1alpha1.Placement{Weights: weights{"pve1": 0, "pve2": 0, "pve3": 0}}, vms: 6, want: map[string]int{"pve1": 2, "pve2": 2, "pve3": 2}},
		{name: "the heavy one is offline", nodes: nodes("pve1"), where: v1alpha1.Placement{Weights: weights{"pve1": 100}}, vms: 4, want: map[string]int{"pve2": 2, "pve3": 2}},
		{name: "a weight doesn't allow a node", nodes: nodes(), where: v1alpha1.Placement{Nodes: []string{"pve2", "pve3"}, Weights: weights{"pve1": 100}}, vms: 4, want: map[string]int{"pve2": 2, "pve3": 2}},
		{name: "no node left", nodes: nodes("pve1"), where: v1alpha1.Placement{Nodes: []string{"pve1"}, Weights: weights{"pve1": 5}}, vms: 1, wantErr: true},
	} {
		var vms []v1alpha1.VMStatus
		got := map[string]int{}
		var err error
		for range tt.vms {
			var node string
			if node, err = pickNode(tt.nodes, tt.where, vms, tt.failed, nil); err != nil {
				break
			}
			got[node]++
			vms = append(vms, v1alpha1.VMStatus{Node: node})
		}
		if (err != nil) != tt.wantErr || !tt.wantErr && !maps.Equal(got, tt.want) {
			t.Errorf("%s: %v, %v; want %v", tt.name, got, err, tt.want)
		}
	}
}

func TestNodeWeightsInvalid(t *testing.T) {
	for name, w := range map[string]v1alpha1.NodeWeight{"negative": -1, "too-much": 101} {
		np := validVMNodePool("weights-"+name, "none")
		np.Spec.Placement.Weights = map[string]v1alpha1.NodeWeight{"pve1": w}
		if err := k8sClient.Create(context.Background(), np); err == nil {
			t.Errorf("%s: accepted", name)
			_ = k8sClient.Delete(context.Background(), np)
		}
	}
}
