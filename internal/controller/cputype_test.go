package controller

import (
	"strings"
	"testing"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// A VM without any CPU type is reported once. A type of the pool or of the template is kept, and
// nothing is said.
func TestNoCPUType(t *testing.T) {
	for name, tt := range map[string]struct {
		pool, template, want string
		warned               int
	}{
		"none":     {warned: 1},
		"pool":     {pool: "host", want: "host"},
		"template": {template: "x86-64-v3", want: "x86-64-v3"},
		"both":     {pool: "host", template: "x86-64-v3", want: "host"},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.instantClone = true
			if tt.template != "" {
				pve.vms[9000].cfg["cpu"], pve.vms[9001].cfg["cpu"] = tt.template, tt.template
			}
			cic := readyConfig(t, pve, "cpu-"+name+"-config", nil)
			np := validVMNodePool("cpu-"+name, cic.Name)
			np.Spec.Replicas, np.Spec.VM.CPUType = ptr(int32(1)), tt.pool
			create(t, np)
			r := newNodePoolReconciler(pve)
			for range 8 {
				mustReconcile(t, r, np.Name)
			}
			vms := getNodePool(t, np.Name).Status.VMs
			if len(vms) != 1 || vms[0].Phase != v1alpha1.VMPhaseReady {
				t.Fatalf("VMs = %+v, want one that is Ready", vms)
			}
			if got := pve.vms[int(vms[0].VMID)].cfg["cpu"]; got != tt.want {
				t.Errorf("cpu = %q, want %q", got, tt.want)
			}
			if got := strings.Count(drainEvents(r), "NoCPUType"); got != tt.warned {
				t.Errorf("%d warnings, want %d", got, tt.warned)
			}
		})
	}
}

func TestTemplateCPUType(t *testing.T) {
	tt := newTemplateTest(t, "template-cpu", func(s *v1alpha1.VMTemplateSpec) { s.CPUType = "x86-64-v2-AES" })
	tt.want(tt.pass(12), v1alpha1.ReasonReady)
	found := 0
	for _, vm := range tt.pve.vms {
		if vm.cfg["name"] == "template-cpu" {
			found++
			if got := vm.cfg["cpu"]; got != "x86-64-v2-AES" {
				t.Errorf("cpu = %q", got)
			}
		}
	}
	if found == 0 {
		t.Error("no template was built")
	}
}
