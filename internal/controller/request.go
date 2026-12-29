package controller

import (
	"context"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// Replacing particular VMs that somebody names in ReplaceAnnotation. It is done like the
// replacement of outdated VMs, see replace.go.

// cordonedAnnotation on a node says that it was already cordoned when its VM was to be replaced.
const cordonedAnnotation = "pvekit.dev/cordoned-before"

// toReplace returns the names in a node pool's ReplaceAnnotation.
func toReplace(np *v1alpha1.VMNodePool) []string {
	return splitNames(np.Annotations[v1alpha1.ReplaceAnnotation])
}

// splitNames returns the names in the value of an annotation.
func splitNames(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
}

// named reports whether name is that of a VM, now or before it got its address.
func named(e *v1alpha1.VMStatus, name string) bool {
	return e.Name == name || e.InitialName != "" && e.InitialName == name
}

// forgetReplaced takes the names of VMs that are being deleted or don't exist off
// ReplaceAnnotation. This happens before the pass does anything else: the next VM can have the
// same name, and must not be replaced as well.
func (r *VMNodePoolReconciler) forgetReplaced(ctx context.Context, np *v1alpha1.VMNodePool) error {
	names := toReplace(np)
	if len(names) == 0 {
		return nil
	}
	var keep, unknown []string
	for _, name := range names {
		at := slices.IndexFunc(np.Status.VMs, func(e v1alpha1.VMStatus) bool { return named(&e, name) })
		switch {
		case at < 0:
			unknown = append(unknown, name)
		case np.Status.VMs[at].Phase != v1alpha1.VMPhaseDeleting:
			keep = append(keep, name)
		}
	}
	if len(keep) == len(names) {
		return nil
	}
	np.Annotations[v1alpha1.ReplaceAnnotation] = strings.Join(keep, ",")
	if len(keep) == 0 {
		delete(np.Annotations, v1alpha1.ReplaceAnnotation)
	}
	if err := r.Update(ctx, np); err != nil {
		return err
	}
	if len(unknown) > 0 {
		record(r.Recorder, np, corev1.EventTypeWarning, "ReplacingStopped", "the VMNodePool has no VM "+list(unknown, ", ")+" that could be replaced")
	}
	return nil
}

// markRequested records in the status which VMs are to be replaced because of ReplaceAnnotation or
// MaintenanceAnnotation. VMs that are being deleted keep the mark, for freesName.
func (p *pass) markRequested() {
	names := toReplace(p.nodePool)
	for i := range p.nodePool.Status.VMs {
		e := &p.nodePool.Status.VMs[i]
		if e.Phase == v1alpha1.VMPhaseDeleting {
			continue
		}
		mark(e, v1alpha1.OutdatedRequested, slices.ContainsFunc(names, func(name string) bool { return named(e, name) }))
		mark(e, v1alpha1.OutdatedMaintenance, inMaintenance(p.nodePool, e.Node))
	}
}

// mark adds a reason to those why a VM is to be replaced, or removes it.
func mark(e *v1alpha1.VMStatus, reason v1alpha1.OutdatedReason, on bool) {
	switch {
	case on == slices.Contains(e.Outdated, reason):
	case on:
		e.Outdated = append(e.Outdated, reason)
	default:
		e.Outdated = slices.DeleteFunc(e.Outdated, func(r v1alpha1.OutdatedReason) bool { return r == reason })
	}
}

// isRequest reports whether a reason is that somebody asked for it, and not a change.
func isRequest(r v1alpha1.OutdatedReason) bool {
	return r == v1alpha1.OutdatedRequested || r == v1alpha1.OutdatedMaintenance
}

// requested reports whether somebody asked to replace a VM, by its name or its Proxmox node.
func requested(e *v1alpha1.VMStatus) bool {
	return slices.ContainsFunc(e.Outdated, isRequest)
}

// askedAndBroken reports whether somebody asked to replace a VM whose node doesn't work. Its pods
// could never leave: the kubelet, which confirms that they have ended, doesn't answer.
func askedAndBroken(o old) bool {
	return o.node != nil && requested(o.vm) && !isNodeReady(o.node)
}

// isOld reports whether something a VM was built from has changed.
func isOld(e *v1alpha1.VMStatus) bool {
	return slices.ContainsFunc(e.Outdated, func(r v1alpha1.OutdatedReason) bool { return !isRequest(r) })
}

// mustGo reports whether a VM is to be replaced: because somebody asked for it, or because it is
// outdated and the node pool replaces such VMs.
func mustGo(np *v1alpha1.VMNodePool, e *v1alpha1.VMStatus) bool {
	return requested(e) || replacesOutdated(np) && isOld(e)
}
