package controller

import (
	"fmt"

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

// poolSize is the size of the VMs that a node pool's replicas get.
func poolSize(np *v1alpha1.VMNodePool) vmSize {
	return vmSize{np.Spec.VM.Cores, mib(np.Spec.VM.Memory)}
}

// sizeOf returns the size of one of a node pool's VMs. Those that an earlier version of the
// operator began to create have none in the status.
func sizeOf(np *v1alpha1.VMNodePool, e *v1alpha1.VMStatus) vmSize {
	if e.Memory == nil {
		return poolSize(np)
	}
	return vmSize{e.Cores, mib(*e.Memory)}
}
