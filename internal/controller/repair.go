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

// Repairing VMs that stay unhealthy: one restart, and a new VM when that didn't help. One VM of
// a node pool at a time, and none while too many are unhealthy: the cause is then probably
// something that they share, and new VMs wouldn't be better.

const (
	defaultRepairAfter  = 10 * time.Minute
	defaultMaxUnhealthy = "40%"
	// repairMemory is how long a VM must be well before it gets another restart rather than being
	// replaced.
	repairMemory = time.Hour
)

// sick is an unhealthy VM, and why it counts as one.
type sick struct {
	vm      *v1alpha1.VMStatus
	why     string
	replace bool // because a restart wouldn't help
}

// repair takes the repair of unhealthy VMs one step further, and says in the condition
// RepairingVMs what it does or waits for.
func (p *pass) repair(ctx context.Context) {
	np := p.nodePool
	if p.deleting {
		return
	}
	if np.Spec.Repair == nil {
		for i := range np.Status.VMs {
			np.Status.VMs[i].UnhealthySince, np.Status.VMs[i].RestartedAt = nil, nil
		}
		meta.RemoveStatusCondition(&np.Status.Conditions, v1alpha1.ConditionRepairing)
		return
	}
	c := p.repairNext(ctx)
	c.Type, c.ObservedGeneration = v1alpha1.ConditionRepairing, np.Generation
	meta.SetStatusCondition(&np.Status.Conditions, c)
}

func (p *pass) repairNext(ctx context.Context) metav1.Condition {
	np := p.nodePool
	waiting := func(format string, args ...any) metav1.Condition {
		return notReady(v1alpha1.ReasonWaiting, format, args...)
	}
	after, err := repairAfter(np)
	if err != nil {
		return waiting("repair.after: %v", err)
	}
	p.recheckIn(noticeWithin(after))
	var nodes corev1.NodeList
	if err := p.Reader.List(ctx, &nodes, client.MatchingLabels{nodePoolLabel: np.Name}); err != nil {
		p.recheckIn(time.Minute)
		return unknown(v1alpha1.ReasonReadError, "listing nodes: %v", err)
	}
	var configs v1alpha1.HostConfigList
	if err := p.List(ctx, &configs); err != nil {
		p.recheckIn(time.Minute)
		return unknown(v1alpha1.ReasonReadError, "listing HostConfigs: %v", err)
	}
	join := joinOf(np, configs.Items)
	vms := np.Status.VMs
	active := activeVMs(vms)
	unhealthy := 0
	var may []sick
	var stay []string
	underway := ""
	for _, i := range active {
		e := &vms[i]
		if e.Phase == v1alpha1.VMPhaseCreating || e.Phase == v1alpha1.VMPhaseStarting {
			underway = e.Name + " is starting"
		}
		var node *corev1.Node
		if at := slices.IndexFunc(nodes.Items, func(n corev1.Node) bool { return n.Name == e.Name }); at >= 0 {
			node = &nodes.Items[at]
		}
		why, left, replace := "", "", false
		switch offline, isOffline := p.offline[int(e.VMID)]; {
		case isOffline:
			why, left = offline, offline
		case e.TakenAddress != "":
			why, left = "its address is taken", "it is replaced because its address is taken"
		case node == nil && e.Phase == v1alpha1.VMPhaseReady && join != nil && joinedBefore(join, e, p.now()):
			why = "its Kubernetes node was deleted"
			// A kubelet registers again when it starts. The agent of k3s and RKE2 doesn't: a server
			// refuses the certificate of a node that is gone, and the join's token has expired.
			replace = agentOf(join) != nil
		case node != nil && isNodeReady(node), node == nil && e.Phase == v1alpha1.VMPhaseReady:
			// It is well.
		case node != nil:
			why = "its Kubernetes node isn't Ready"
			switch {
			case isSet(node, v1alpha1.DoNotDisruptAnnotation):
				left = "its node is protected by " + v1alpha1.DoNotDisruptAnnotation
			case node.Spec.Unschedulable:
				left = "its node is cordoned"
			}
		case e.Phase == v1alpha1.VMPhaseFailed:
			why = "it failed: " + e.Message
		default:
			continue // it is still coming up
		}
		if why != "" {
			unhealthy++
		}
		if why == "" || left != "" {
			e.UnhealthySince = nil
			if left != "" {
				stay = append(stay, e.Name+": "+left)
			} else if e.RestartedAt != nil && p.now().Sub(e.RestartedAt.Time) >= repairMemory {
				e.RestartedAt = nil
			}
			continue
		}
		if e.UnhealthySince == nil {
			e.UnhealthySince = &metav1.Time{Time: p.now()}
		}
		since := e.UnhealthySince.Time
		if e.RestartedAt != nil && e.RestartedAt.After(since) {
			since = e.RestartedAt.Time
			if p.now().Sub(since) < after {
				underway = e.Name + " was restarted a short time ago"
			}
		}
		if wait := after - p.now().Sub(since); wait > 0 {
			p.recheckIn(min(wait, time.Minute))
			stay = append(stay, fmt.Sprintf("%s: %s, for less than %s", e.Name, why, after))
			continue
		}
		p.recheckIn(time.Minute)
		may = append(may, sick{e, why, replace})
	}
	if n := p.leavingVMs(); n > 0 {
		underway = fmt.Sprintf("%d VM(s) are being deleted", n)
	}
	most := budgetNodes(maxUnhealthy(np), len(active))
	switch {
	case unhealthy == 0:
		return notReady(v1alpha1.ReasonHealthy, "all VMs are healthy")
	case unhealthy > most:
		return waiting("%d of %d VMs are unhealthy, and repair.maxUnhealthy allows %d: nothing is repaired, because the cause is probably somewhere else", unhealthy, len(active), most)
	case p.cic == nil || p.problem != nil:
		return waiting("%d unhealthy VM(s) stay for now: the configuration isn't ready, see the condition Ready", unhealthy)
	case underway != "":
		return waiting("%d unhealthy VM(s); waiting: %s", unhealthy, underway)
	case len(may) == 0:
		return waiting("%d unhealthy VM(s) stay for now: %s", unhealthy, list(stay, "; "))
	}
	slices.SortStableFunc(may, func(a, b sick) int { return a.vm.UnhealthySince.Compare(b.vm.UnhealthySince.Time) })
	return p.repairVM(ctx, may[0])
}

// repairVM restarts a VM, or marks it for deletion when that has been tried or can't help: a
// VM that never came up would do the same again.
func (p *pass) repairVM(ctx context.Context, s sick) metav1.Condition {
	e := s.vm
	working := func(format string, args ...any) metav1.Condition {
		c := notReady(v1alpha1.ReasonRepairing, format, args...)
		c.Status = metav1.ConditionTrue
		return c
	}
	cameUp := len(e.Addresses) > 0
	obs := p.vms[int(e.VMID)]
	if obs == nil {
		return notReady(v1alpha1.ReasonWaiting, "%s isn't in Proxmox now", e.Name)
	}
	if cameUp && !s.replace && e.RestartedAt == nil && obs.res.Status == "running" { // one that is off can't be started
		// A guest that still works, but not for Kubernetes, can write its data to the disk.
		p.busy = true
		upid, err := p.Proxmox.ShutdownVM(ctx, obs.res.Node, int(e.VMID), shutdownTimeout)
		if err != nil {
			if !proxmox.IsTransient(err) {
				p.errs = append(p.errs, fmt.Errorf("VM %s: restarting it: %w", e.Name, err))
			}
			return working("restarting VM %s: %v", e.Name, err)
		}
		e.RestartedAt = &metav1.Time{Time: p.now()}
		vmRepairs.WithLabelValues(p.nodePool.Name, "restart").Inc()
		p.event(ctx, e, warning, "Repairing", "restarting VM %s (VMID %d): %s", e.Name, e.VMID, s.why)
		if _, err := p.follow(ctx, int(e.VMID), "shutting the VM down to restart it", upid); err != nil {
			p.errs = append(p.errs, fmt.Errorf("VM %s: shutting it down to restart it: %w", e.Name, err))
		}
		return working("restarting VM %s: %s", e.Name, s.why) // advance starts it, as any VM that is off
	}
	if !cameUp {
		p.setBackoff() // the next one may fail in the same way, so ever more time passes in between
	}
	vmRepairs.WithLabelValues(p.nodePool.Name, "replace").Inc()
	p.event(ctx, e, warning, "Repairing", "replacing VM %s (VMID %d): %s", e.Name, e.VMID, s.why)
	e.Phase, e.Message, e.EmptySince, e.UnderusedSince = v1alpha1.VMPhaseDeleting, "it was unhealthy", nil, nil
	return working("replacing VM %s: %s", e.Name, s.why)
}

// noticeWithin returns how long the next look at healthy VMs may take, so that something that is to
// last for after before it counts isn't noticed much later.
func noticeWithin(after time.Duration) time.Duration { return max(time.Minute, after/4) }

// repairAfter returns how long a VM must be unhealthy before it is repaired.
func repairAfter(np *v1alpha1.VMNodePool) (time.Duration, error) {
	if s := np.Spec.Repair.After; s != "" {
		return time.ParseDuration(s)
	}
	return defaultRepairAfter, nil
}

func maxUnhealthy(np *v1alpha1.VMNodePool) string {
	if s := np.Spec.Repair.MaxUnhealthy; s != "" {
		return s
	}
	return defaultMaxUnhealthy
}
