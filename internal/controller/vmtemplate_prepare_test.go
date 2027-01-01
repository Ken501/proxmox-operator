package controller

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// newPrepareTest returns a VMTemplate whose VM answers with the host name in *host.
func newPrepareTest(t *testing.T, name string, mutate func(*v1alpha1.TemplatePreparation)) (*templateTest, *string) {
	t.Helper()
	tt := newTemplateTest(t, name, func(s *v1alpha1.VMTemplateSpec) {
		s.Prepare = &v1alpha1.TemplatePreparation{UserData: "#cloud-config\npackages: [nginx]\n", ISOStorage: "local", Network: v1alpha1.NetworkSpec{Bridge: "vmbr1", VLAN: ptr(int32(7))}}
		if mutate != nil {
			mutate(s.Prepare)
		}
	})
	host := "tpl"
	tt.pve.hostName = func(int, string) (string, error) { return host, nil }
	return tt, &host
}

// phase goes on until the only template is in the phase.
func (tt *templateTest) phase(want v1alpha1.TemplatePhase) *v1alpha1.VMTemplate {
	tt.t.Helper()
	var vmt *v1alpha1.VMTemplate
	for range 12 {
		if vmt = tt.pass(1); len(vmt.Status.Templates) == 1 && vmt.Status.Templates[0].Phase == want {
			return vmt
		}
	}
	tt.t.Fatalf("templates = %+v, want one that is %s", vmt.Status.Templates, want)
	return nil
}

// Proxmox lists a VM as stopped for some seconds after it was started, and refuses to start it again.
func TestTemplatePrepareListedLate(t *testing.T) {
	tt, host := newPrepareTest(t, "tpl-prep-late", nil)
	tt.pve.oldList = true
	tt.phase(v1alpha1.TemplatePhasePreparing)
	tt.want(tt.pass(5), v1alpha1.ReasonBuilding)
	*host = cloudinit.PreparedName
	tt.want(tt.pass(6), v1alpha1.ReasonReady)
	if n := tt.count("Power"); n != 2 { // on, and off again
		t.Errorf("started and stopped %d times, want 2; calls = %q", n, tt.pve.calls)
	}
}

func TestTemplatePrepare(t *testing.T) {
	size := resource.MustParse("8Gi")
	tt, host := newPrepareTest(t, "tpl-prep", func(pr *v1alpha1.TemplatePreparation) { pr.DiskSize = &size })
	vmt := tt.phase(v1alpha1.TemplatePhasePreparing)
	vmid := int(vmt.Status.Templates[0].VMID)
	tt.pass(2)
	vm := tt.pve.vms[vmid]
	if !vm.running || vm.template {
		t.Fatalf("VM = %+v, want it running", vm)
	}
	if c := vm.cfg; c["cores"] != "2" || c["memory"] != "2048" || !strings.HasSuffix(c["net0"], "bridge=vmbr1,tag=7") || !strings.Contains(c["scsi0"], "size=8192M") {
		t.Errorf("configuration = %v", c)
	}
	iso := tt.pve.isos["pve1/"+volumeOf(vm.cfg["ide2"])]
	if !bytes.Contains(iso, []byte("nginx")) || !bytes.Contains(iso, []byte(cloudinit.PreparedName)) {
		t.Error("the ISO lacks the user's cloud-config or the script that cleans up")
	}
	tt.want(tt.pass(5), v1alpha1.ReasonBuilding)
	if tt.count("ConvertToTemplate") != 0 {
		t.Fatal("became a template before it was done")
	}
	// One that crashed isn't done: it's started again.
	vm.running = false
	tt.pass(3)
	if !vm.running || vm.template || tt.count("UploadISO") != 1 {
		t.Fatalf("after a crash: running %v, template %v", vm.running, vm.template)
	}

	*host = cloudinit.PreparedName
	tt.want(tt.pass(6), v1alpha1.ReasonReady)
	if vm.running || !vm.template || tt.count("Shutdown") != 1 {
		t.Errorf("VM = %+v, want a template", vm)
	}
	if c := vm.cfg; c["net0"] != "" || c["ide2"] != "" || c["cores"] != "1" {
		t.Errorf("configuration = %v, want what is only for the preparation gone", c)
	}
	if len(tt.pve.isos) != 0 {
		t.Errorf("left behind: %d images or ISOs", len(tt.pve.isos))
	}
	// The status is lost: the template says itself what it was prepared with.
	tt.pve.calls = nil
	lost := tt.get()
	lost.Status = v1alpha1.VMTemplateStatus{}
	if err := k8sClient.Status().Update(context.Background(), lost); err != nil {
		t.Fatal(err)
	}
	tt.want(tt.pass(3), v1alpha1.ReasonReady)
	// More memory for the next time doesn't make another template.
	tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Prepare.Cores = 4 })
	tt.want(tt.pass(3), v1alpha1.ReasonReady)
	if n := tt.count("CreateVMFromImage"); n != 0 {
		t.Errorf("%d new templates", n)
	}
	// Other contents do, and the old one stays until then.
	*host = "tpl"
	tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Prepare.UserData = "#cloud-config\npackages: [tmux]\n" })
	tt.pass(8)
	if got := tt.built(); !slices.Equal(got, []string{"tpl-prep@pve1", "tpl-prep@pve1"}) || !tt.pve.vms[vmid].template {
		t.Fatalf("templates = %q", got)
	}
	*host = cloudinit.PreparedName
	tt.want(tt.pass(8), v1alpha1.ReasonReady)
	if name := tt.pve.vms[vmid].cfg["name"]; name != "tpl-prep"+oldSuffix {
		t.Errorf("the old template is called %q", name)
	}
}

func TestTemplatePrepareFails(t *testing.T) {
	for name, tc := range map[string]struct {
		host string
		file func(int, string) (string, error)
		want string
	}{
		"error":    {cloudinit.PrepareFailedName, func(_ int, path string) (string, error) { return "E: no\n package " + path, nil }, "E: no package " + cloudinit.PrepareErrorFile},
		"long":     {cloudinit.PrepareFailedName, func(int, string) (string, error) { return strings.Repeat("é", 5000) + "the end\xff", nil }, "ééthe end?"},
		"no-files": {cloudinit.PrepareFailedName, func(_ int, path string) (string, error) { return "", missingFile(path) }, "its console"},
		"timeout":  {"tpl", nil, "not done after 10m0s: cloud-init is at work"},
	} {
		t.Run(name, func(t *testing.T) {
			tt, host := newPrepareTest(t, "tpl-prep-"+name, func(pr *v1alpha1.TemplatePreparation) {
				pr.Timeout = &metav1.Duration{Duration: 10 * time.Minute}
			})
			tt.pve.guestFile = tc.file
			tt.phase(v1alpha1.TemplatePhasePreparing)
			tt.pass(2)
			*host = tc.host
			if name == "timeout" {
				tt.want(tt.pass(1), v1alpha1.ReasonBuilding)
				tt.now = tt.now.Add(10 * time.Minute)
			}
			vmt := tt.pass(1)
			tt.want(vmt, v1alpha1.ReasonBuildFailed)
			if msg := vmt.Status.Templates[0].Message; !strings.Contains(msg, tc.want) || len(msg) > maxConditionMessage {
				t.Errorf("message = %q, want %q", msg, tc.want)
			}
			// The next try begins with nothing left of this one.
			*host = cloudinit.PreparedName
			tt.now = tt.now.Add(buildRetry)
			tt.want(tt.pass(16), v1alpha1.ReasonReady)
			if len(tt.pve.vms) != len(newFakeProxmox().vms)+1 || len(tt.pve.isos) != 0 {
				t.Errorf("%d VMs and %d files left", len(tt.pve.vms), len(tt.pve.isos))
			}
		})
	}
}

// Someone deletes the VM, or Proxmox forgets the task that shuts it down.
func TestTemplatePrepareSurprises(t *testing.T) {
	tt, host := newPrepareTest(t, "tpl-prep-surprise", nil)
	vmt := tt.phase(v1alpha1.TemplatePhasePreparing)
	tt.pass(2)
	delete(tt.pve.vms, int(vmt.Status.Templates[0].VMID))
	vmt = tt.pass(1)
	tt.want(vmt, v1alpha1.ReasonBuildFailed)
	if msg := vmt.Status.Templates[0].Message; !strings.Contains(msg, "the VM is gone") {
		t.Errorf("message = %q", msg)
	}
	tt.now = tt.now.Add(buildRetry)
	tt.phase(v1alpha1.TemplatePhasePreparing)
	tt.pass(2)
	*host = cloudinit.PreparedName
	vmt = tt.phase(v1alpha1.TemplatePhaseConverting)
	vm := tt.pve.vms[int(vmt.Status.Templates[0].VMID)]
	vm.running = true
	tt.pve.tasks = map[string]proxmox.TaskStatus{}
	vmt.Status.Templates[0].Task = ""
	if err := k8sClient.Status().Update(context.Background(), vmt); err != nil {
		t.Fatal(err)
	}
	tt.want(tt.pass(6), v1alpha1.ReasonReady)
	if vm.running || !vm.template {
		t.Errorf("VM = %+v, want a template that is off", vm)
	}
}

// Deleting a VMTemplate while its VM runs leaves nothing.
func TestTemplatePrepareDeleted(t *testing.T) {
	tt, _ := newPrepareTest(t, "tpl-prep-deleted", nil)
	tt.phase(v1alpha1.TemplatePhasePreparing)
	tt.pass(2)
	if err := k8sClient.Delete(context.Background(), tt.get()); err != nil {
		t.Fatal(err)
	}
	if vmt := tt.pass(8); vmt.Name != "" || len(tt.built()) != 0 || len(tt.pve.isos) != 0 {
		t.Errorf("still there: %+v, %q, %d files", vmt.Status, tt.built(), len(tt.pve.isos))
	}
}

func TestTemplatePrepareProblems(t *testing.T) {
	odd, small := resource.MustParse("100000001"), resource.MustParse("1Mi")
	for name, tc := range map[string]struct {
		mutate func(*v1alpha1.TemplatePreparation)
		reason string
	}{
		"yaml":    {func(pr *v1alpha1.TemplatePreparation) { pr.UserData = "#cloud-config\n- a\n" }, v1alpha1.ReasonInvalidUserData},
		"iso":     {func(pr *v1alpha1.TemplatePreparation) { pr.ISOStorage = "local-lvm" }, v1alpha1.ReasonStorageContentMissing},
		"disk":    {func(pr *v1alpha1.TemplatePreparation) { pr.DiskSize = &odd }, v1alpha1.ReasonInvalidSpec},
		"memory":  {func(pr *v1alpha1.TemplatePreparation) { pr.Memory = &small }, v1alpha1.ReasonInvalidSpec},
		"timeout": {func(pr *v1alpha1.TemplatePreparation) { pr.Timeout = &metav1.Duration{} }, v1alpha1.ReasonInvalidSpec},
	} {
		t.Run(name, func(t *testing.T) {
			tt, _ := newPrepareTest(t, "tpl-prep-bad-"+name, tc.mutate)
			tt.want(tt.pass(2), tc.reason)
			if tt.count("DownloadImage") != 0 {
				t.Error("began anyway")
			}
		})
	}
}
