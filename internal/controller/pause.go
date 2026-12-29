package controller

import (
	"context"
	"errors"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// Messages of a paused node pool's VMs.
const (
	poweredOff = "powered off; it isn't started while the node pool is paused"
	noAddress  = "running, but the QEMU guest agent hasn't reported an address"
	halfMade   = "not finished; it goes on when the node pool isn't paused anymore"
	halfGone   = "being deleted; it goes on when the node pool isn't paused anymore"
)

// isPaused reports whether the operator only watches obj.
func isPaused(obj client.Object) bool { return isSet(obj, v1alpha1.PausedAnnotation) }

// isSet reports whether obj has an annotation that holds the operator back. Any value but
// "false" sets it: a misspelt one must not let the operator go on.
func isSet(obj client.Object, annotation string) bool {
	v, ok := obj.GetAnnotations()[annotation]
	return ok && v != "false"
}

// pausedCondition returns the Ready condition of a paused object; c is what it would be.
func pausedCondition(c metav1.Condition) metav1.Condition {
	return notReady(v1alpha1.ReasonPaused, "paused by the annotation %s; %s", v1alpha1.PausedAnnotation, c.Message)
}

// watch updates the status of a paused node pool. It changes nothing in Proxmox, and nothing
// in Kubernetes but the status. An error of Proxmox is only reported: it may well be the
// reason for the pause.
func (p *pass) watch(ctx context.Context, base *v1alpha1.VMNodePool) (ctrl.Result, error) {
	configCond, problem, _, _ := p.check(ctx, p.nodePool)
	p.problem = problem
	err := p.observe(ctx)
	if err != nil {
		c := unknown(v1alpha1.ReasonProxmoxError, "%v", err)
		p.problem = &c
	} else {
		p.look(ctx)
		p.maintenance()
	}
	ready := p.readyCondition()
	if p.deleting {
		ready.Message = fmt.Sprintf("its %d VM(s) are deleted when it isn't paused anymore", len(p.nodePool.Status.VMs))
		if err != nil {
			ready.Message += "; " + err.Error()
		}
	}
	p.setConditions(configCond, pausedCondition(ready))
	if perr := p.patchStatus(ctx, p.nodePool, base); perr != nil {
		return ctrl.Result{}, errors.Join(err, perr)
	}
	return ctrl.Result{RequeueAfter: min(failedRequeue, p.ResyncPeriod)}, nil
}

// look updates status.vms with what observe found. VMs that aren't in the status yet are
// left for later.
func (p *pass) look(ctx context.Context) {
	for i := range p.nodePool.Status.VMs {
		e := &p.nodePool.Status.VMs[i]
		vmid := int(e.VMID)
		if e.Phase == v1alpha1.VMPhaseDeleting {
			e.Message = halfGone
			// Its pods get the whole time again to leave.
			e.DrainStartedAt = nil
			continue
		}
		if why, ok := p.offline[vmid]; ok {
			e.Message = why
			continue
		}
		vm, ok := p.vms[vmid]
		if ok {
			e.Node = vm.res.Node
		}
		up := e.Phase == v1alpha1.VMPhaseReady || e.Phase == v1alpha1.VMPhaseStarting
		switch {
		case ok && vm.asked && vm.addrsErr == nil && len(vm.addrs) > 0:
			p.checkUp(ctx, e, vm.res.Node, vmid, vm.cfg)
		case e.Phase == v1alpha1.VMPhaseCreating:
			e.Message = halfMade
		case !ok && up:
			// The next check that isn't paused cleans up after it and replaces it.
			e.Phase, e.Message = v1alpha1.VMPhaseFailed, fmt.Sprintf("no longer in Proxmox, or not in the pool %q", p.Pool)
		case !ok || !up:
		default:
			running, err := p.isRunning(ctx, vm, vmid)
			switch {
			case err != nil:
				e.Message = fmt.Sprintf("reading the VM's status: %v", err)
			case !running:
				e.Phase, e.Message = v1alpha1.VMPhaseStarting, poweredOff
			case e.Message == poweredOff:
				// Someone started it; it may take VMReadyTimeout from now.
				e.StartedAt, e.Message = &metav1.Time{Time: p.now()}, noAddress
			case e.Phase == v1alpha1.VMPhaseStarting:
				e.Message = noAddress
			default:
				p.learnHostKeys(ctx, e, vm.res.Node, vmid)
			}
		}
	}
}
