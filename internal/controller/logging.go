package controller

import (
	"context"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// What each level logs: info has what changed, debug adds each step and each Proxmox
// request that changes something or fails, trace adds the other Proxmox requests.
const debug = 1

// vmLog returns the pass's logger with the fields that name a VM.
func vmLog(ctx context.Context, e *v1alpha1.VMStatus) logr.Logger {
	return ctrl.LoggerFrom(ctx).WithValues("vm", e.Name, "vmid", e.VMID, "node", e.Node)
}

// logConditions logs the conditions that changed. A new message for the same reason is
// progress, so it's only logged at debug.
func logConditions(ctx context.Context, before, after []metav1.Condition) {
	for _, c := range after {
		old := meta.FindStatusCondition(before, c.Type)
		if old != nil && old.Status == c.Status && old.Reason == c.Reason && old.Message == c.Message {
			continue
		}
		log := ctrl.LoggerFrom(ctx)
		if old != nil && old.Status == c.Status && old.Reason == c.Reason {
			log = log.V(debug)
		}
		log.Info("condition "+c.Type+" is "+string(c.Status)+": "+c.Message, "condition", c.Type, "status", c.Status, "reason", c.Reason)
	}
}

// logVMs logs the VMs that failed, and at debug every other change of a VM's phase or
// message.
func logVMs(ctx context.Context, before, after []v1alpha1.VMStatus) {
	old := map[string]v1alpha1.VMStatus{}
	for _, e := range before {
		old[e.Name] = e
	}
	for _, e := range after {
		was := old[e.Name]
		if was.Phase == e.Phase && was.Message == e.Message {
			continue
		}
		log := vmLog(ctx, &e).WithValues("phase", e.Phase)
		switch {
		case e.Phase == v1alpha1.VMPhaseFailed && was.Phase != e.Phase:
			log.Info("VM failed: "+e.Message, "previousPhase", was.Phase)
		case was.Phase != e.Phase:
			log.V(debug).Info("VM changed phase", "previousPhase", was.Phase, "message", e.Message)
		default:
			log.V(debug).Info("VM: " + e.Message)
		}
	}
}
