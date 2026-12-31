package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// VMIDRange limits the VMIDs the operator gives its VMs.
type VMIDRange struct {
	Min, Max int
}

// ParseVMIDRange parses "MIN-MAX". An empty string means no range.
func ParseVMIDRange(s string) (*VMIDRange, error) {
	if s == "" {
		return nil, nil
	}
	lo, hi, ok := strings.Cut(s, "-")
	minID, err1 := strconv.Atoi(strings.TrimSpace(lo))
	maxID, err2 := strconv.Atoi(strings.TrimSpace(hi))
	if !ok || err1 != nil || err2 != nil || minID < 100 || maxID < minID || maxID > 999999999 {
		return nil, fmt.Errorf("VMID range %q must be MIN-MAX with 100 <= MIN <= MAX <= 999999999", s)
	}
	return &VMIDRange{Min: minID, Max: maxID}, nil
}

// pickNode chooses the Proxmox node for a new VM: among the online nodes the node pool
// allows, the one with the fewest of the node pool's VMs for its weight, then the most free
// memory. Other strategies than Spread choose differently; free is what the nodes have left of
// what the strategy goes by. Nodes with the weight 0 come after the others, and those in failed,
// where creating a VM failed recently, last, the oldest failure first.
func pickNode(nodes []proxmox.Resource, where v1alpha1.Placement, vms []v1alpha1.VMStatus, failed map[string]time.Time, free map[string]float64) (string, error) {
	perNode := map[string]int{}
	for _, vm := range vms {
		if vm.Phase != v1alpha1.VMPhaseDeleting {
			perNode[vm.Node]++
		}
	}
	var candidates []proxmox.Resource
	for _, n := range nodes {
		if online(nodes, n.Node) && (len(where.Nodes) == 0 || slices.Contains(where.Nodes, n.Node)) {
			candidates = append(candidates, n)
		}
	}
	if len(candidates) == 0 {
		return "", errors.New("no allowed Proxmox node is online")
	}
	slices.SortFunc(candidates, func(a, b proxmox.Resource) int {
		// A node that didn't fail has the zero time, which is before any other.
		if d := failed[a.Node].Compare(failed[b.Node]); d != 0 {
			return d
		}
		x, y := weightOf(where, a.Node), weightOf(where, b.Node)
		if (x == 0) != (y == 0) {
			return y - x
		}
		x, y = max(x, 1), max(y, 1) // among nodes with the weight 0, all count the same
		switch where.Strategy {
		case v1alpha1.PlacementPack:
			if d := cmp.Or(y-x, perNode[b.Node]-perNode[a.Node]); d != 0 {
				return d
			}
		case v1alpha1.PlacementMostFreeMemory, v1alpha1.PlacementMostFreeCPU:
			if d := cmp.Compare(max(0, free[b.Node])*float64(y), max(0, free[a.Node])*float64(x)); d != 0 {
				return d
			}
		}
		// How full each would be with one more VM, for its weight, as x and y share the VMs.
		if d := (perNode[a.Node]+1)*y - (perNode[b.Node]+1)*x; d != 0 {
			return d
		}
		if d := (b.MaxMem - b.Mem) - (a.MaxMem - a.Mem); d != 0 {
			if d > 0 {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Node, b.Node)
	})
	return candidates[0].Node, nil
}

// weightOf returns the weight of a Proxmox node, 1 when it has none.
func weightOf(where v1alpha1.Placement, node string) int {
	if w, ok := where.Weights[node]; ok {
		return int(w)
	}
	return 1
}

func online(nodes []proxmox.Resource, node string) bool {
	return slices.ContainsFunc(nodes, func(n proxmox.Resource) bool { return n.Node == node && n.Status == "online" })
}

// pickTemplate chooses the template to clone for a VM on node: the one on that node,
// otherwise the first one on an online node, which Proxmox clones across nodes when its
// disks are on shared storage.
func pickTemplate(templates []v1alpha1.TemplateRef, nodes []proxmox.Resource, node string) (v1alpha1.TemplateRef, error) {
	if len(templates) == 0 {
		return v1alpha1.TemplateRef{}, errors.New("the CloudInitConfig has no templates")
	}
	for _, t := range templates {
		if t.Node == node {
			return t, nil
		}
	}
	for _, t := range templates {
		if online(nodes, t.Node) {
			return t, nil
		}
	}
	return v1alpha1.TemplateRef{}, errors.New("no Proxmox node with a template is online")
}

// takenByPools adds the VMIDs in the status of every VMNodePool. Proxmox gives the VMID of a VM that
// was just deleted to the next one. If that is another pool's, the pool that had it takes the new VM
// for its own, moved somewhere else, and never cleans up. So it has to see first that its VM is gone.
func takenByPools(ctx context.Context, reader client.Reader, taken map[int]bool) error {
	var pools v1alpha1.VMNodePoolList
	if err := reader.List(ctx, &pools); err != nil { // not from the cache, which may lag behind
		return fmt.Errorf("listing VMNodePools, for the VMIDs in use: %w", err)
	}
	for _, np := range pools.Items {
		for _, e := range np.Status.VMs {
			taken[int(e.VMID)] = true
		}
	}
	return nil
}

// allocateVMID returns a free VMID that isn't in taken. Without a range it starts at
// the next free VMID Proxmox suggests. One in failed is only used when no other is free.
func allocateVMID(ctx context.Context, pve ProxmoxAPI, r *VMIDRange, taken, failed map[int]bool) (int, error) {
	if r == nil {
		next, err := pve.NextID(ctx)
		if err != nil {
			return 0, err
		}
		r = &VMIDRange{Min: next, Max: 999999999}
	}
	lastResort := 0
	for id := r.Min; id <= r.Max; id++ {
		if taken[id] {
			continue // a VM of this pass took it; its clone hasn't started yet
		}
		if failed[id] && lastResort != 0 {
			continue
		}
		free, err := pve.VMIDFree(ctx, id)
		if err != nil {
			return 0, err
		}
		if free && !failed[id] {
			return id, nil
		}
		if free {
			lastResort = id
		}
	}
	if lastResort != 0 {
		return lastResort, nil
	}
	return 0, fmt.Errorf("no free VMID left in %d-%d", r.Min, r.Max)
}
