package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Replacing the VMs of a Proxmox node that is offline. Such a VM is marked for deletion, so that it
// no longer counts and the pool gets a new one elsewhere: one at a time, and only if that is possible. It is deleted when its node is back.
// "Offline" isn't proof that a VM is off: Proxmox may only have lost the network between its nodes.
// Nothing here moves the old VM's disks, so a VM that still runs does no harm to the new one.

const defaultFailoverAfter = 10 * time.Minute

// failover marks the VMs that are lost, and says in the condition FailingOver what it did or
// waits for.
func (p *pass) failover(ctx context.Context) {
	np := p.nodePool
	if p.deleting {
		return
	}
	if np.Spec.Failover == nil {
		for i := range np.Status.VMs {
			np.Status.VMs[i].LostSince = nil
		}
		meta.RemoveStatusCondition(&np.Status.Conditions, v1alpha1.ConditionFailover)
		return
	}
	c := p.failoverNext(ctx)
	c.Type, c.ObservedGeneration = v1alpha1.ConditionFailover, np.Generation
	meta.SetStatusCondition(&np.Status.Conditions, c)
}

func (p *pass) failoverNext(ctx context.Context) metav1.Condition {
	np := p.nodePool
	waiting := func(format string, args ...any) metav1.Condition {
		return notReady(v1alpha1.ReasonWaiting, format, args...)
	}
	after, err := failoverAfter(np)
	if err != nil {
		return waiting("failover.after: %v", err)
	}
	p.recheckIn(noticeWithin(after))
	down := map[string]bool{} // offline Proxmox nodes that have VMs of the pool
	var there []*v1alpha1.VMStatus
	for i := range np.Status.VMs {
		e := &np.Status.VMs[i]
		if !p.nodeDown(e.Node) || p.offline[int(e.VMID)] == "" {
			e.LostSince = nil
			continue
		}
		down[e.Node] = true
		if e.Phase != v1alpha1.VMPhaseDeleting {
			there = append(there, e)
		}
	}
	if len(down) == 0 {
		return notReady(v1alpha1.ReasonHealthy, "no Proxmox node with VMs of the pool is offline")
	}

	var nodes corev1.NodeList
	if len(there) > 0 {
		if err := p.Reader.List(ctx, &nodes, client.MatchingLabels{nodePoolLabel: np.Name}); err != nil {
			return unknown(v1alpha1.ReasonReadError, "listing nodes: %v", err)
		}
	}
	var lost []*v1alpha1.VMStatus
	var stay []string
	for _, e := range there {
		why := ""
		switch {
		case slices.ContainsFunc(nodes.Items, func(n corev1.Node) bool { return n.Name == e.Name && isNodeReady(&n) }):
			why = "its Kubernetes node is Ready, so it still runs"
		case p.managedByHA(int(e.VMID)):
			why = "Proxmox HA takes care of it"
		}
		if why != "" {
			e.LostSince = nil
			stay = append(stay, e.Name+": "+why)
			continue
		}
		if e.LostSince == nil {
			e.LostSince = &metav1.Time{Time: p.now()}
		}
		if p.now().Sub(e.LostSince.Time) < after {
			stay = append(stay, fmt.Sprintf("%s: lost for less than %s", e.Name, after))
			continue
		}
		lost = append(lost, e)
	}
	names := make([]string, 0, len(down))
	for n := range down {
		names = append(names, n)
	}
	slices.Sort(names)
	switch most := max(1, int(np.Spec.Failover.MaxNodes)); {
	case len(there) == 0:
	case len(down) > most:
		return waiting("%d Proxmox nodes are offline (%s), and failover.maxNodes allows %d: no VM is replaced, because the cause is probably the network", len(down), list(names, ", "), most)
	case len(lost) == 0:
		return waiting("offline: %s; its VMs stay for now: %s", list(names, ", "), list(stay, "; "))
	}
	if len(lost) > 0 {
		if why := p.giveUpLost(ctx, lost[0]); why != "" {
			return waiting("%d lost VM(s) of %s stay until they can be replaced: %s", len(lost), list(names, ", "), why)
		}
		lost = lost[1:]
	}
	replaced := len(np.Status.VMs) - len(activeVMs(np.Status.VMs)) - p.leavingVMs()
	c := notReady(v1alpha1.ReasonFailedOver, "%d VM(s) replaced, %d to go; the old ones are deleted when their Proxmox node is back: %s", replaced, len(lost), list(names, ", "))
	c.Status = metav1.ConditionTrue
	return c
}

// giveUpLost marks a lost VM for deletion if this pass can create one in its place. Otherwise it
// returns why not: the old VM may come back with its node, which is better than none.
func (p *pass) giveUpLost(ctx context.Context, e *v1alpha1.VMStatus) string {
	np := p.nodePool
	if p.cic == nil || p.problem != nil {
		return "the configuration isn't ready, see the condition Ready"
	}
	size := sizeOf(np, e)
	if !slices.Contains(sizesOf(np), size) {
		size = poolSize(np)
	}
	have := len(activeVMs(np.Status.VMs))
	if have < wanted(np) && p.exceedsLimits(size) == "" {
		return "the VM before is still to be created"
	}
	old := *e
	e.Phase = v1alpha1.VMPhaseDeleting // so that it counts towards no limit
	if have <= wanted(np) {
		why := p.exceedsLimits(size)
		if why == "" {
			around, err := p.lookAround(ctx)
			if err == nil {
				_, _, err = p.place(around, size)
			}
			if err != nil {
				why = err.Error()
			}
		}
		if why != "" {
			*e = old
			return why
		}
	}
	p.event(ctx, e, warning, "FailingOver", "replacing VM %s (VMID %d): Proxmox node %s has been offline since %s", e.Name, e.VMID, e.Node, e.LostSince.UTC().Format(time.RFC3339))
	vmRepairs.WithLabelValues(np.Name, "failover").Inc()
	e.EmptySince, e.UnderusedSince, e.UnhealthySince = nil, nil, nil
	e.Message = fmt.Sprintf("Proxmox node %s is offline, the VM is deleted when it's back", e.Node)
	p.busy = true // others may follow
	return ""
}

// nodeDown reports whether Proxmox says that a node is offline. One that is online and only
// doesn't answer the API may well run its VMs.
func (p *pass) nodeDown(node string) bool {
	return slices.ContainsFunc(p.nodes, func(n proxmox.Resource) bool {
		return n.Node == node && n.Status != "online" && n.Status != unanswering
	})
}

// managedByHA reports whether Proxmox HA starts the VM elsewhere by itself.
func (p *pass) managedByHA(vmid int) bool {
	return slices.ContainsFunc(p.guests, func(g proxmox.Resource) bool {
		return int(g.VMID) == vmid && g.HAState != "" && g.HAState != "ignored"
	})
}

// leavingVMs is how many VMs are being deleted, without those that wait for their Proxmox node: that
// may take days, and nothing else should wait for it.
func (p *pass) leavingVMs() int {
	n := 0
	for i := range p.nodePool.Status.VMs {
		e := &p.nodePool.Status.VMs[i]
		if e.Phase == v1alpha1.VMPhaseDeleting && p.offline[int(e.VMID)] == "" {
			n++
		}
	}
	return n
}

// failoverAfter returns how long a VM must be lost before it is replaced.
func failoverAfter(np *v1alpha1.VMNodePool) (time.Duration, error) {
	if s := np.Spec.Failover.After; s != "" {
		return time.ParseDuration(s)
	}
	return defaultFailoverAfter, nil
}
