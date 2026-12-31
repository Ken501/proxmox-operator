package controller

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// CloudInitConfigs look for their template again when a VMTemplate has built or replaced one, and
// not at every step of the build.
func TestTemplatesBuilt(t *testing.T) {
	vmt := func(templates ...v1alpha1.BuiltTemplate) *v1alpha1.VMTemplate {
		return &v1alpha1.VMTemplate{Status: v1alpha1.VMTemplateStatus{Templates: templates}}
	}
	in := func(vmid int32, phase v1alpha1.TemplatePhase) v1alpha1.BuiltTemplate {
		return v1alpha1.BuiltTemplate{Node: "pve1", VMID: vmid, Phase: phase}
	}
	const ready, converting = v1alpha1.TemplatePhaseReady, v1alpha1.TemplatePhaseConverting
	for name, tc := range map[string]struct {
		before, after *v1alpha1.VMTemplate
		want          bool
	}{
		"next step":     {vmt(in(100, v1alpha1.TemplatePhaseImporting)), vmt(in(100, converting)), false},
		"built":         {vmt(in(100, converting)), vmt(in(100, ready)), true},
		"another built": {vmt(in(100, ready), in(101, converting)), vmt(in(100, ready), in(101, ready)), true},
		"replaced":      {vmt(in(100, ready)), vmt(in(102, ready)), true},
		"gone":          {vmt(in(100, ready)), vmt(), true},
		"other order":   {vmt(in(100, ready), in(101, ready)), vmt(in(101, ready), in(100, ready)), false},
		"no change":     {vmt(in(100, ready)), vmt(in(100, ready)), false},
	} {
		if got := templatesBuilt.Update(event.UpdateEvent{ObjectOld: tc.before, ObjectNew: tc.after}); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if !templatesBuilt.Delete(event.DeleteEvent{Object: vmt()}) {
		t.Error("a deleted VMTemplate must count")
	}
}

func TestConfigsOfTemplate(t *testing.T) {
	for name, template := range map[string]string{"watch-a": "watch-tpl", "watch-b": "watch-other"} {
		create(t, &v1alpha1.CloudInitConfig{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.CloudInitConfigSpec{
			Template: v1alpha1.TemplateSelector{Name: template}, Storage: "local-lvm", ISOStorage: "local",
			Network: v1alpha1.VMNetworkSpec{NetworkSpec: v1alpha1.NetworkSpec{Bridge: "vmbr0"}},
		}})
	}
	r := &CloudInitConfigReconciler{Client: k8sClient}
	got := r.configsOfTemplate(context.Background(), &v1alpha1.VMTemplate{ObjectMeta: metav1.ObjectMeta{Name: "watch-tpl"}})
	if len(got) != 1 || got[0].Name != "watch-a" {
		t.Errorf("requests = %v, want only watch-a", got)
	}
}
