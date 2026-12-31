package controller

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// The API server doesn't answer when what is left of a VM is to be deleted. The VM stays in the
// status until that worked, also when the operator restarts in between.
func TestLeftoversTriedAgain(t *testing.T) {
	for name, tt := range map[string]struct {
		what string // the call that fails
		of   func(any) bool
		gone bool // the VM was deleted by hand, not by the operator
	}{
		"left-node-get":     {"get", func(o any) bool { _, ok := o.(*corev1.Node); return ok }, true},
		"left-node-delete":  {"delete", func(o any) bool { _, ok := o.(*corev1.Node); return ok }, true},
		"left-node-deleted": {"delete", func(o any) bool { _, ok := o.(*corev1.Node); return ok }, false},
		"left-iso-config":   {"get", func(o any) bool { _, ok := o.(*v1alpha1.CloudInitConfig); return ok }, true},
	} {
		t.Run(name, func(t *testing.T) {
			pve, r, node := drainSetup(t, name)
			vmid := int(getNodePool(t, name).Status.VMs[0].VMID)
			scaleTo(t, name, 0)
			if tt.gone {
				delete(pve.vms, vmid)
			} else {
				for range 6 {
					if pve.vms[vmid] != nil {
						_ = reconcileOnce(t, r, name)
					}
				}
			}
			if pve.vms[vmid] != nil || nodeGone(t, node.Name) || len(pve.isos) != 1 {
				t.Fatalf("VM there: %v, node gone: %v, %d ISOs", pve.vms[vmid] != nil, nodeGone(t, node.Name), len(pve.isos))
			}
			failed := 0
			flaky := flakyClient{k8sClient, func(what string, obj any) (error, error) {
				// The first read of a CloudInitConfig in a pass is the pass's own.
				if what == tt.what && tt.of(obj) {
					if failed++; failed == 1 || failed == 2 && name == "left-iso-config" {
						if failed == 1 && name == "left-iso-config" {
							return nil, nil
						}
						return errors.New("no answer"), nil
					}
				}
				return nil, nil
			}}
			r.Client, r.Reader = flaky, flaky
			if err := reconcileOnce(t, r, name); err == nil || !strings.Contains(err.Error(), "is gone") {
				t.Errorf("the first pass returned %v", err)
			}
			if vms := getNodePool(t, name).Status.VMs; len(vms) != 1 || !strings.Contains(vms[0].Message, "no answer") {
				t.Fatalf("message = %q, want the VM to stay and say why; %+v", vms[0].Message, vms)
			}
			again := newNodePoolReconciler(pve) // a restart
			again.DrainTimeout = r.DrainTimeout
			for range 3 {
				mustReconcile(t, again, name)
			}
			if vms := getNodePool(t, name).Status.VMs; len(vms) != 0 || !nodeGone(t, node.Name) || len(pve.isos) != 0 {
				t.Errorf("status.vms = %+v, node gone: %v, %d ISOs", vms, nodeGone(t, node.Name), len(pve.isos))
			}
		})
	}
}

// An operator that may not delete nodes doesn't keep the VM forever.
func TestLeftoverNodeForbidden(t *testing.T) {
	const name = "left-forbidden"
	pve, r, node := drainSetup(t, name)
	scaleTo(t, name, 0)
	pve.vms = map[int]*fakeVM{9000: pve.vms[9000]}
	r.Client = flakyClient{k8sClient, func(what string, obj any) (error, error) {
		if _, ok := obj.(*corev1.Node); ok && what == "delete" {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, node.Name, errors.New("no")), nil
		}
		return nil, nil
	}}
	mustReconcile(t, r, name)
	if vms := getNodePool(t, name).Status.VMs; len(vms) != 0 || nodeGone(t, node.Name) {
		t.Errorf("status.vms = %+v, node gone: %v", vms, nodeGone(t, node.Name))
	}
}
