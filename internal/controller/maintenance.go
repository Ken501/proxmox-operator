package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Emptying Proxmox nodes that somebody names in MaintenanceAnnotation. They get no new VMs, and
// those they have are replaced like the ones in ReplaceAnnotation, see replace.go.

// toEmpty returns the Proxmox nodes in a node pool's MaintenanceAnnotation.
func toEmpty(np *v1alpha1.VMNodePool) []string {
	return v1alpha1.SplitNames(np.Annotations[v1alpha1.MaintenanceAnnotation])
}

func inMaintenance(np *v1alpha1.VMNodePool, node string) bool {
	return slices.Contains(toEmpty(np), node)
}

// noOtherNode returns why a VM on a Proxmox node under maintenance can't get a successor on another
// one, "" when it can. It matters to VMs with fixed names, which go before their successor comes.
func (p *pass) noOtherNode(ctx context.Context, e *v1alpha1.VMStatus) string {
	if len(p.nodePool.Spec.VMNames) == 0 || !inMaintenance(p.nodePool, e.Node) {
		return ""
	}
	around, err := p.lookAround(ctx)
	if err == nil {
		_, _, err = p.place(around, sizeOf(p.nodePool, e))
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

// maintenance says how far the node pool is with emptying Proxmox nodes. It comes after everything
// that creates, moves or deletes VMs.
func (p *pass) maintenance() {
	np := p.nodePool
	np.Status.EmptiedProxmoxNodes = ""
	names := toEmpty(np)
	if len(names) == 0 {
		meta.RemoveStatusCondition(&np.Status.Conditions, v1alpha1.ConditionEmptying)
		return
	}
	c := p.emptying(names)
	c.Type, c.ObservedGeneration = v1alpha1.ConditionEmptying, np.Generation
	meta.SetStatusCondition(&np.Status.Conditions, c)
	if c.Reason == v1alpha1.ReasonEmpty {
		np.Status.EmptiedProxmoxNodes = np.Annotations[v1alpha1.MaintenanceAnnotation]
	}
}

func (p *pass) emptying(names []string) metav1.Condition {
	np := p.nodePool
	var missing []string
	for _, name := range names {
		if !slices.ContainsFunc(p.nodes, func(n proxmox.Resource) bool { return n.Node == name }) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return notReady(v1alpha1.ReasonNodeNotFound, "the annotation %s names Proxmox nodes that don't exist or aren't visible to the operator's API token: %s", v1alpha1.MaintenanceAnnotation, list(missing, ", "))
	}
	var left []string
	for _, e := range np.Status.VMs {
		if slices.Contains(names, e.Node) {
			left = append(left, fmt.Sprintf("%s on %s", e.Name, e.Node))
		}
	}
	if len(left) == 0 {
		return notReady(v1alpha1.ReasonEmpty, "no VM of the pool is on %s", strings.Join(names, ", "))
	}
	c := notReady(v1alpha1.ReasonEmptying, "%d VM(s) left: %s", len(left), list(left, ", "))
	c.Status = metav1.ConditionTrue
	if r := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionReplacing); r != nil && r.Status != metav1.ConditionTrue {
		c.Message += "; " + r.Message
	}
	return c
}
