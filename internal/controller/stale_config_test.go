package controller

import (
	"testing"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// A config's status has the templates of the config before until it has been checked again. A VM
// created in that moment would be a clone of the wrong one.
func TestJustChangedConfig(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "just-changed-config", func(spec *v1alpha1.CloudInitConfigSpec) {
		spec.Template = v1alpha1.TemplateSelector{VMID: ptr(int32(9000))}
	})
	pve.mu.Lock()
	other := *pve.vms[9000]
	other.vmid = 9007
	pve.vms[9007] = &other
	pve.mu.Unlock()
	cic.Spec.Template.VMID = ptr(int32(9007))
	update(t, cic)

	np := validVMNodePool("just-changed", cic.Name)
	np.Spec.Replicas = ptr(int32(1))
	create(t, np)
	for range 3 {
		mustReconcile(t, r, np.Name)
	}
	if got := getNodePool(t, np.Name); len(got.Status.VMs) != 0 || pve.clones() != 0 {
		t.Fatalf("%d clones before the change was checked: %+v", pve.clones(), got.Status.VMs)
	}

	if err := reconcileOnce(t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}, cic.Name); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, r, np.Name)
	if got := getNodePool(t, np.Name); len(got.Status.VMs) != 1 || pve.clones() != 1 || pve.count("CloneVM 9007") != 1 {
		t.Errorf("VMs %+v, calls %v; want one clone of 9007", got.Status.VMs, pve.calls)
	}
}
