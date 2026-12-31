package controller

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Which Proxmox nodes can take another VM.

// surroundings is what the choice of a node depends on besides the node pool itself.
type surroundings struct {
	storages []proxmox.Storage
	pools    []v1alpha1.VMNodePool // the others
	mappings []proxmox.PCIMapping  // only read when the VMs get PCI devices
}

func (p *pass) lookAround(ctx context.Context) (surroundings, error) {
	var s surroundings
	var err error
	if s.storages, err = p.Proxmox.Storages(ctx); err != nil {
		return s, fmt.Errorf("listing storages: %w", err)
	}
	devices := len(p.nodePool.Spec.VM.PCIDevices) > 0
	if devices {
		if s.mappings, err = p.Proxmox.PCIMappings(ctx); err != nil {
			return s, fmt.Errorf("listing PCI resource mappings: %w", err)
		}
	}
	if where := p.nodePool.Spec.Placement; !devices && where.MinFreeMemory == nil && (where.Strategy == "" || where.Strategy == v1alpha1.PlacementSpread) {
		return s, nil
	}
	var list v1alpha1.VMNodePoolList
	if err := p.List(ctx, &list); err != nil {
		return s, fmt.Errorf("listing VMNodePools: %w", err)
	}
	s.pools = slices.DeleteFunc(list.Items, func(np v1alpha1.VMNodePool) bool { return np.Name == p.nodePool.Name })
	return s, nil
}

// withRoom returns the Proxmox nodes that can take another VM of the node pool. When there is
// none, it returns why. Nodes that can't be used anyway are left to pickNode.
func (p *pass) withRoom(s surroundings, size vmSize) ([]proxmox.Resource, error) {
	where := p.nodePool.Spec.Placement
	var fit []proxmox.Resource
	var why []string
	for _, node := range p.nodes {
		if !online(p.nodes, node.Node) || len(where.Nodes) > 0 && !slices.Contains(where.Nodes, node.Node) {
			continue
		}
		if inMaintenance(p.nodePool, node.Node) {
			why = append(why, node.Node+": it is under maintenance")
			continue
		}
		if msg := p.noRoom(node, s, size); msg != "" {
			why = append(why, node.Node+": "+msg)
			continue
		}
		fit = append(fit, node)
	}
	if len(fit) == 0 && len(why) > 0 {
		return nil, fmt.Errorf("no Proxmox node can take another VM: %s", strings.Join(why, "; "))
	}
	return fit, nil
}

// noRoom returns why a Proxmox node can't take another VM of a size, "" when it can.
func (p *pass) noRoom(node proxmox.Resource, s surroundings, size vmSize) string {
	for _, id := range []string{p.cic.Spec.Storage, p.cic.Spec.ISOStorage} {
		if i := slices.IndexFunc(s.storages, func(st proxmox.Storage) bool { return st.Storage == id }); i >= 0 && !s.storages[i].AvailableOn(node.Node) {
			return fmt.Sprintf("storage %s isn't available there", id)
		}
	}
	for _, d := range p.nodePool.Spec.VM.ExtraDisks {
		id := cmp.Or(d.Storage, p.cic.Spec.Storage)
		i := slices.IndexFunc(s.storages, func(st proxmox.Storage) bool { return st.Storage == id })
		switch {
		case i < 0:
			return fmt.Sprintf("the storage %s of the extra disk %s doesn't exist, or the token has no grant on it", id, d.Name)
		case !s.storages[i].Allows("images"):
			return fmt.Sprintf("the storage %s of the extra disk %s doesn't allow the content type images", id, d.Name)
		case !s.storages[i].AvailableOn(node.Node):
			return fmt.Sprintf("the storage %s of the extra disk %s isn't available there", id, d.Name)
		}
	}
	if msg := p.noDevice(node.Node, s, nil); msg != "" {
		return msg
	}
	if most := p.nodePool.Spec.Placement.MaxVMsPerNode; most != nil {
		if n := vmsOn(p.nodePool, node.Node); n >= int(*most) {
			return fmt.Sprintf("it has %d VM(s) of this pool (placement.maxVMsPerNode)", n)
		}
	}
	keep, also := p.nodePool.Spec.Placement.MinFreeMemory, ", and placement.minFreeMemory"
	if keep == nil && p.nodePool.Spec.Placement.Strategy == v1alpha1.PlacementPack {
		keep, also = &resource.Quantity{}, "" // it would fill one node without end
	}
	if keep == nil {
		return ""
	}
	if node.MaxMem <= 0 {
		return "Proxmox doesn't say how much memory it has"
	}
	left := p.memoryLeft(node, s)
	if need := size.bytes() + keep.Value(); left < need {
		return fmt.Sprintf("%s of memory left, %s needed (%s for the VM%s)", inMiB(max(0, left)), inMiB(need), size.memory(), also)
	}
	return ""
}

// vmsOn returns how many of the node pool's VMs are on a Proxmox node, also those that are being
// created or deleted.
func vmsOn(np *v1alpha1.VMNodePool, node string) int {
	n := 0
	for _, e := range np.Status.VMs {
		if e.Node == node {
			n++
		}
	}
	return n
}

// left returns what the Proxmox nodes have left of what the strategy goes by, nil when it goes by
// the number of VMs.
func (p *pass) left(nodes []proxmox.Resource, s surroundings) map[string]float64 {
	free := map[string]float64{}
	for _, node := range nodes {
		switch p.nodePool.Spec.Placement.Strategy {
		case v1alpha1.PlacementMostFreeMemory:
			free[node.Node] = float64(p.memoryLeft(node, s))
		case v1alpha1.PlacementMostFreeCPU:
			free[node.Node] = float64(node.MaxCPU)*(1-float64(node.CPU)) - p.promisedCores(node.Node, s)
		default:
			return nil
		}
	}
	return free
}

func (p *pass) memoryLeft(node proxmox.Resource, s surroundings) int64 {
	return int64(node.MaxMem) - int64(node.Mem) - p.promised(node.Node, s)
}

// promisedCores returns the cores of the operator's VMs on a Proxmox node that aren't up yet.
// What the others use is part of the node's load.
func (p *pass) promisedCores(node string, s surroundings) float64 {
	var sum float64
	for _, np := range append([]v1alpha1.VMNodePool{*p.nodePool}, s.pools...) {
		for _, e := range np.Status.VMs {
			if e.Node == node && (e.Phase == v1alpha1.VMPhaseCreating || e.Phase == v1alpha1.VMPhaseStarting) {
				sum += float64(sizeOf(&np, &e).cores)
			}
		}
	}
	return sum
}

// promised returns the memory that the operator's VMs on a Proxmox node were given and don't use
// yet. A VM that was just created uses almost none.
func (p *pass) promised(node string, s surroundings) int64 {
	var sum int64
	for _, np := range append([]v1alpha1.VMNodePool{*p.nodePool}, s.pools...) {
		for _, e := range np.Status.VMs {
			given, used, on := sizeOf(&np, &e).bytes(), int64(0), e.Node
			if i := slices.IndexFunc(p.guests, func(g proxmox.Resource) bool { return g.VMID == proxmox.Int(e.VMID) }); i >= 0 {
				g := p.guests[i]
				on, used = g.Node, int64(g.Mem)
				if e.Phase != v1alpha1.VMPhaseCreating && g.MaxMem > 0 { // until then it may still have the template's
					given = int64(g.MaxMem)
				}
			}
			if on == node {
				sum += max(0, given-used)
			}
		}
	}
	return sum
}

func inMiB(bytes int64) string {
	return resource.NewQuantity(bytes>>20<<20, resource.BinarySI).String()
}
