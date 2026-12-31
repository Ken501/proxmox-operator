package controller

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// try goes on like pass, but errors are fine.
func (tt *templateTest) try(n int, d time.Duration) *v1alpha1.VMTemplate {
	tt.t.Helper()
	for range n {
		_, _ = tt.r.Reconcile(context.Background(), requestFor(tt.name))
		tt.now = tt.now.Add(d)
	}
	return tt.get()
}

// refuse makes the calls that contain text fail.
func (tt *templateTest) refuse(text string, err error) {
	tt.pve.before = func(call string) {
		tt.pve.err = nil
		if text != "" && strings.Contains(call, text) {
			tt.pve.err = err
		}
	}
}

var noAnswer = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}

// The first node's VM can't be created, and the second node's template gets the VMID meanwhile. The
// next try on the first node must leave that template alone.
func TestTemplateSameVMID(t *testing.T) {
	for name, recorded := range map[string]bool{"tpl-vmid": false, "tpl-vmid-old": true} {
		t.Run(name, func(t *testing.T) {
			tt := newTemplateTest(t, name, func(s *v1alpha1.VMTemplateSpec) { s.Nodes = []string{"pve1", "pve2"} })
			tt.refuse("CreateVMFromImage pve1", &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "no space left"})
			vmt := tt.try(30, 5*time.Second)
			if len(vmt.Status.Templates) != 2 || vmt.Status.Templates[0].Phase != v1alpha1.TemplatePhaseFailed || vmt.Status.Templates[1].Phase != v1alpha1.TemplatePhaseReady {
				t.Fatalf("templates = %+v", vmt.Status.Templates)
			}
			second := vmt.Status.Templates[1].VMID
			if vmt.Status.Templates[0].VMID == second {
				t.Errorf("both have the VMID %d", second)
			}
			if recorded { // by an earlier version
				vmt.Status.Templates[0].VMID = second
				if err := k8sClient.Status().Update(context.Background(), vmt); err != nil {
					t.Fatal(err)
				}
			}
			tt.refuse("", nil)
			vmt = tt.try(60, 30*time.Second)
			tt.want(vmt, v1alpha1.ReasonReady)
			if n := tt.count("DeleteVM"); n > 0 {
				t.Errorf("deleted %d VMs", n)
			}
			if got := tt.built(); len(got) != 2 || got[0] != name+"@pve1" || got[1] != name+"@pve2" {
				t.Errorf("templates = %v", got)
			}
		})
	}
}

// Deleting the ISO fails for a while. The template waits for that, but not forever.
func TestTemplateISOTriedAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		left int
	}{"tpl-iso-again": {noAnswer, 0}, "tpl-iso-never": {noAnswer, 1}, "tpl-iso-forbidden": {&proxmox.APIError{StatusCode: http.StatusForbidden, Message: "no"}, 1}} {
		t.Run(name, func(t *testing.T) {
			tt, host := newPrepareTest(t, name, nil)
			tt.phase(v1alpha1.TemplatePhasePreparing)
			*host = cloudinit.PreparedName
			tt.refuse(":iso/", tc.err)
			vmt := tt.try(8, 5*time.Second)
			if waits := vmt.Status.Templates[0].Phase == v1alpha1.TemplatePhaseConverting && tt.count("ConvertToTemplate") == 0; waits == proxmox.IsForbidden(tc.err) {
				t.Errorf("waits for the ISO: %v; templates = %+v", waits, vmt.Status.Templates)
			}
			if tc.left == 0 {
				tt.refuse("", nil)
			}
			vmt = tt.try(12, time.Minute)
			tt.want(vmt, v1alpha1.ReasonReady)
			if len(tt.pve.isos) != tc.left {
				t.Errorf("files = %d, want %d", len(tt.pve.isos), tc.left)
			}
			if n := tt.count("CreateVMFromImage"); n != 1 {
				t.Errorf("built it %d times", n)
			}
		})
	}
}

// The ISO is uploaded and can't be attached, and then nothing is to be prepared any more.
func TestTemplateISONotAttached(t *testing.T) {
	tt, _ := newPrepareTest(t, "tpl-iso-loose", nil)
	tt.refuse("ide2=", &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "no"})
	tt.phase(v1alpha1.TemplatePhaseFailed)
	if len(tt.pve.isos) == 0 {
		t.Fatal("no ISO was uploaded")
	}
	tt.refuse("", nil)
	tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Prepare = nil })
	// The new build has the image that the old one leaves.
	tt.want(tt.try(30, 5*time.Second), v1alpha1.ReasonReady)
	if n := tt.count("CreateVMFromImage"); n != 2 {
		t.Errorf("made %d VMs, want one for each `prepare`", n)
	}
	for file := range tt.pve.isos {
		t.Errorf("%s is left", file)
	}
}

// Only a failed build on another node is recorded with the VMID of a template that is there.
func TestTemplateOtherNodeRecorded(t *testing.T) {
	tt := newTemplateTest(t, "tpl-vmid-other", nil)
	vmt := tt.try(12, 5*time.Second)
	tt.want(vmt, v1alpha1.ReasonReady)
	vmt.Status.Templates[0].Node, vmt.Status.Templates[0].Phase = "pve2", v1alpha1.TemplatePhaseFailed
	if err := k8sClient.Status().Update(context.Background(), vmt); err != nil {
		t.Fatal(err)
	}
	vmt = tt.try(12, 5*time.Second)
	tt.want(vmt, v1alpha1.ReasonReady)
	if len(vmt.Status.Templates) != 1 || vmt.Status.Templates[0].Node != "pve1" || tt.count("CreateVMFromImage") != 1 || tt.count("DeleteVM") != 0 {
		t.Errorf("templates = %+v, after making %d VMs and deleting %d", vmt.Status.Templates, tt.count("CreateVMFromImage"), tt.count("DeleteVM"))
	}
}
