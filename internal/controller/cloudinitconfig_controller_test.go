package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestCloudInitConfigReconcile(t *testing.T) {
	tests := []struct {
		name          string
		mutate        func(*v1alpha1.CloudInitConfigSpec, *fakeProxmox)
		wantStatus    metav1.ConditionStatus
		wantReason    string
		wantMessage   string
		wantTemplates []v1alpha1.TemplateRef
		wantErr       bool
	}{
		{
			name:          "template on two nodes",
			mutate:        func(*v1alpha1.CloudInitConfigSpec, *fakeProxmox) {},
			wantStatus:    metav1.ConditionTrue,
			wantReason:    v1alpha1.ReasonReady,
			wantTemplates: []v1alpha1.TemplateRef{{Node: "pve1", VMID: 9000}, {Node: "pve2", VMID: 9001}},
		},
		{
			name: "template by VMID",
			mutate: func(s *v1alpha1.CloudInitConfigSpec, _ *fakeProxmox) {
				s.Template = v1alpha1.TemplateSelector{VMID: ptr(int32(9001))}
			},
			wantStatus:    metav1.ConditionTrue,
			wantReason:    v1alpha1.ReasonReady,
			wantTemplates: []v1alpha1.TemplateRef{{Node: "pve2", VMID: 9001}},
		},
		{
			name: "VMID of a VM that isn't a template",
			mutate: func(s *v1alpha1.CloudInitConfigSpec, _ *fakeProxmox) {
				s.Template = v1alpha1.TemplateSelector{VMID: ptr(int32(100))}
			},
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonTemplateNotFound,
			wantMessage: "with VMID 100",
		},
		{
			name: "missing template",
			mutate: func(s *v1alpha1.CloudInitConfigSpec, _ *fakeProxmox) {
				s.Template.Name = "debian-13"
			},
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonTemplateNotFound,
			wantMessage: `named "debian-13"`,
		},
		{
			name: "template with the operator's own tag",
			mutate: func(_ *v1alpha1.CloudInitConfigSpec, f *fakeProxmox) {
				f.vms[9001].cfg["tags"] = "golden;" + managedTag
			},
			wantStatus:    metav1.ConditionFalse,
			wantReason:    v1alpha1.ReasonTemplateNotUsable,
			wantMessage:   `template 9001 (`,
			wantTemplates: []v1alpha1.TemplateRef{{Node: "pve1", VMID: 9000}, {Node: "pve2", VMID: 9001}},
		},
		{
			name: "another template with that tag doesn't matter",
			mutate: func(s *v1alpha1.CloudInitConfigSpec, f *fakeProxmox) {
				s.Template = v1alpha1.TemplateSelector{VMID: ptr(int32(9000))}
				f.vms[9001].cfg["tags"] = managedTag
			},
			wantStatus: metav1.ConditionTrue,
			wantReason: v1alpha1.ReasonReady,
		},
		{
			name:        "missing storage",
			mutate:      func(s *v1alpha1.CloudInitConfigSpec, _ *fakeProxmox) { s.Storage = "ceph" },
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonStorageNotFound,
			wantMessage: `storage "ceph"`,
		},
		{
			name: "disabled storage",
			mutate: func(_ *v1alpha1.CloudInitConfigSpec, f *fakeProxmox) {
				f.storages[1].Disable = 1
			},
			wantStatus: metav1.ConditionFalse,
			wantReason: v1alpha1.ReasonStorageNotFound,
		},
		{
			name:        "ISO storage without iso content",
			mutate:      func(s *v1alpha1.CloudInitConfigSpec, _ *fakeProxmox) { s.ISOStorage = "local-lvm" },
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonStorageContentMissing,
			wantMessage: `doesn't allow the "iso" content type`,
		},
		{
			name: "user data that isn't YAML",
			mutate: func(s *v1alpha1.CloudInitConfigSpec, _ *fakeProxmox) {
				s.UserData = "#cloud-config\npackages: [htop"
			},
			wantStatus: metav1.ConditionFalse,
			wantReason: v1alpha1.ReasonInvalidUserData,
		},
		{
			name:        "commands that aren't a list",
			mutate:      func(s *v1alpha1.CloudInitConfigSpec, _ *fakeProxmox) { s.UserData = "#cloud-config\nruncmd: reboot\n" },
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonInvalidUserData,
			wantMessage: "runcmd must be a list",
		},
		{
			name: "user set twice",
			mutate: func(s *v1alpha1.CloudInitConfigSpec, _ *fakeProxmox) {
				s.User = "ops"
				s.UserData = "#cloud-config\nusers: [default]\n"
			},
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonInvalidUserData,
			wantMessage: "set the user in one place",
		},
		{
			name:       "Proxmox unreachable",
			mutate:     func(_ *v1alpha1.CloudInitConfigSpec, f *fakeProxmox) { f.err = errProxmoxDown },
			wantStatus: metav1.ConditionUnknown,
			wantReason: v1alpha1.ReasonProxmoxError,
			wantErr:    true,
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pve := newFakeProxmox()
			cic := validCloudInitConfig(fmt.Sprintf("reconcile-cic-%d", i))
			tt.mutate(&cic.Spec, pve)
			create(t, cic)

			r := &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}
			err := reconcileOnce(t, r, cic.Name)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Reconcile error = %v, want error: %v", err, tt.wantErr)
			}
			if tt.wantErr && !errors.Is(err, errProxmoxDown) {
				t.Fatalf("Reconcile error = %v, want it to wrap %v", err, errProxmoxDown)
			}

			var got v1alpha1.CloudInitConfig
			if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: cic.Name}, &got); err != nil {
				t.Fatal(err)
			}
			c := condition(t, got.Status.Conditions, v1alpha1.ConditionReady)
			if c.Status != tt.wantStatus || c.Reason != tt.wantReason {
				t.Errorf("Ready = %s/%s (%s), want %s/%s", c.Status, c.Reason, c.Message, tt.wantStatus, tt.wantReason)
			}
			if !strings.Contains(c.Message, tt.wantMessage) {
				t.Errorf("Ready message = %q, want it to contain %q", c.Message, tt.wantMessage)
			}
			if c.ObservedGeneration != got.Generation || got.Status.ObservedGeneration != got.Generation {
				t.Errorf("observedGeneration = %d/%d, want %d", c.ObservedGeneration, got.Status.ObservedGeneration, got.Generation)
			}
			if tt.wantTemplates != nil && !reflect.DeepEqual(got.Status.Templates, tt.wantTemplates) {
				t.Errorf("templates = %+v, want %+v", got.Status.Templates, tt.wantTemplates)
			}
		})
	}
}

func TestMatchTemplatesIgnoresContainers(t *testing.T) {
	got := matchTemplates([]proxmox.Resource{
		{Type: "lxc", Node: "pve1", VMID: 200, Name: "tpl", Template: 1},
		{Type: "qemu", Node: "pve1", VMID: 201, Name: "tpl", Template: 1},
	}, v1alpha1.TemplateSelector{Name: "tpl"})
	if want := []v1alpha1.TemplateRef{{Node: "pve1", VMID: 201}}; !reflect.DeepEqual(got, want) {
		t.Errorf("matchTemplates = %+v, want %+v", got, want)
	}
}
