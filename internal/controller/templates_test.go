package controller

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestTemplatesToClone(t *testing.T) {
	tpl := func(vmid int, name, tags string) proxmox.Resource {
		return proxmox.Resource{Type: "qemu", VMID: proxmox.Int(vmid), Name: name, Node: "pve1", Template: 1, Tags: tags}
	}
	for _, tt := range []struct {
		name    string
		checked []int32
		guests  []proxmox.Resource
		want    string
	}{
		{"as checked", []int32{1}, []proxmox.Resource{tpl(1, "ubuntu", "")}, "[1]"},
		{"replaced, and the check saw both", []int32{1, 2}, []proxmox.Resource{tpl(1, "ubuntu-replaced", ""), tpl(2, "ubuntu", "")}, "[2]"},
		{"replaced, and the check saw the old one", []int32{1}, []proxmox.Resource{tpl(1, "ubuntu-replaced", ""), tpl(2, "ubuntu", "")}, "[2]"},
		{"another one that isn't checked yet", []int32{1}, []proxmox.Resource{tpl(1, "ubuntu", ""), tpl(2, "ubuntu", "")}, "[1]"},
		{"none is listed", []int32{1}, nil, "[1]"},
		{"replaced by one that the check would refuse", []int32{1}, []proxmox.Resource{tpl(2, "ubuntu", "a;"+managedTag)}, "[]"},
	} {
		p := &pass{cic: &v1alpha1.CloudInitConfig{}, guests: tt.guests}
		p.cic.Spec.Template.Name = "ubuntu"
		for _, vmid := range tt.checked {
			p.cic.Status.Templates = append(p.cic.Status.Templates, v1alpha1.TemplateRef{Node: "pve1", VMID: vmid})
		}
		got := []int32{}
		for _, ref := range p.templates() {
			got = append(got, ref.VMID)
		}
		if fmt.Sprint(got) != tt.want {
			t.Errorf("%s: templates %v, want %s", tt.name, got, tt.want)
		}
	}
}

// The templates are replaced after the CloudInitConfig was checked. New VMs come from the new ones.
func TestCloneFromNewTemplate(t *testing.T) {
	const name = "new-template"
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	np.Spec.Replicas = ptr(int32(2))
	create(t, np)
	pve.mu.Lock()
	for id, old := range maps.Clone(pve.vms) {
		if old.template {
			renewed := *old
			renewed.vmid, renewed.cfg = id+100, maps.Clone(old.cfg)
			pve.vms[id+100] = &renewed
			old.cfg["name"] += "-replaced"
		}
	}
	pve.mu.Unlock()
	mustReconcile(t, r, name)
	clones := slices.DeleteFunc(slices.Clone(pve.calls), func(c string) bool { return !strings.HasPrefix(c, "CloneVM ") })
	if len(clones) != 2 {
		t.Fatalf("clones = %q", clones)
	}
	for _, c := range clones {
		if !strings.HasPrefix(c, "CloneVM 91") {
			t.Errorf("%s: it's from an old template", c)
		}
	}
}
