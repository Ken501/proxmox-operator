package controller

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/api/resource"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// vmSize is what a VM gets of a Proxmox node.
type vmSize struct {
	cores int32
	mib   int64
}

func (s vmSize) bytes() int64 { return s.mib << 20 }

func (s vmSize) memory() *resource.Quantity {
	return resource.NewQuantity(s.bytes(), resource.BinarySI)
}

func (s vmSize) String() string { return fmt.Sprintf("%d cores and %s", s.cores, s.memory()) }

func (s vmSize) compare(o vmSize) int {
	return cmp.Or(cmp.Compare(s.cores, o.cores), cmp.Compare(s.mib, o.mib))
}

// sizesOf returns the sizes that a node pool's VMs can have, the smallest first.
func sizesOf(np *v1alpha1.VMNodePool) []vmSize {
	sizes := []vmSize{poolSize(np)}
	if scalesForPods(np) {
		for _, s := range np.Spec.Scaling.Sizes {
			sizes = append(sizes, vmSize{s.Cores, mib(s.Memory)})
		}
	}
	slices.SortFunc(sizes, vmSize.compare)
	return slices.Compact(sizes)
}

// poolSize is the size of the VMs that a node pool's replicas get.
func poolSize(np *v1alpha1.VMNodePool) vmSize {
	return vmSize{np.Spec.VM.Cores, mib(np.Spec.VM.Memory)}
}

// recoverSizes finds the size of VMs that the status has none for, as it was lost: from Proxmox,
// or for one that isn't configured yet, from the hash of what it is made from.
func (p *pass) recoverSizes(ctx context.Context) error {
	for i := range p.nodePool.Status.VMs {
		e := &p.nodePool.Status.VMs[i]
		obs := p.vms[int(e.VMID)]
		if e.Memory != nil || obs == nil || p.deleting || e.Phase == v1alpha1.VMPhaseDeleting {
			continue
		}
		if managed(obs.cfg) {
			size := p.size(e, obs)
			e.Cores, e.Memory = size.cores, size.memory()
			continue
		}
		if p.cic == nil {
			continue // it isn't configured now either
		}
		if err := p.readKey(ctx); err != nil {
			return err
		}
		hash := descriptionValues(obs.cfg["description"])[v1alpha1.ConfigHashAnnotation]
		for _, size := range sizesOf(p.nodePool) {
			if p.key != nil && hash == configHash(p.key, p.nodePool, size, p.cic) {
				e.Cores, e.Memory = size.cores, size.memory()
			}
		}
	}
	return nil
}

// sizeOf returns the size of one of a node pool's VMs. Those that an earlier version of the
// operator began to create have none in the status.
func sizeOf(np *v1alpha1.VMNodePool, e *v1alpha1.VMStatus) vmSize {
	if e.Memory == nil {
		return poolSize(np)
	}
	return vmSize{e.Cores, mib(*e.Memory)}
}
