package controller

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func linked(s *v1alpha1.CloudInitConfigSpec) { s.CloneMode = v1alpha1.CloneLinked }

func TestLinkedClones(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	for name, mutate := range map[string]func(*v1alpha1.CloudInitConfigSpec){"linked-yes": linked, "linked-no": nil} {
		cic := readyConfig(t, pve, name, mutate)
		np := validVMNodePool(name, cic.Name)
		np.Spec.Replicas = ptr(int32(1))
		create(t, np)
		for range 4 {
			mustReconcile(t, r, name)
		}
		vms := nodePoolNow(t, name).Status.VMs
		if len(vms) == 0 || vms[0].Phase != v1alpha1.VMPhaseReady {
			t.Fatalf("%s: VMs = %+v, conditions %+v", name, vms, nodePoolNow(t, name).Status.Conditions)
		}
		disk := pve.vms[int(vms[0].VMID)].cfg["scsi0"]
		if strings.Contains(disk, "base-") != (mutate != nil) {
			t.Errorf("%s: disk = %q", name, disk)
		}
	}
}

// How a disk was cloned makes no other VM, so changing it replaces none.
func TestCloneModeHash(t *testing.T) {
	np, cic := hashInput()
	before := configHash([]byte("k"), np, poolSize(np), cic)
	linked(&cic.Spec)
	if after := configHash([]byte("k"), np, poolSize(np), cic); after != before {
		t.Errorf("hash = %s, want %s", after, before)
	}
}

func TestLinkedCloneChecks(t *testing.T) {
	for name, tt := range map[string]struct {
		change func(*fakeProxmox)
		mode   v1alpha1.CloneMode
		want   string // part of the message; "" for Ready
	}{
		"ok":            {func(*fakeProxmox) {}, v1alpha1.CloneLinked, ""},
		"lvm":           {func(f *fakeProxmox) { f.storages[1].Type = "lvm" }, v1alpha1.CloneLinked, `storage "local-lvm" of the type lvm can't do linked clones`},
		"lvm-full":      {func(f *fakeProxmox) { f.storages[1].Type = "lvm" }, v1alpha1.CloneFull, ""},
		"elsewhere":     {func(f *fakeProxmox) { f.vms[9001].cfg["scsi0"] = "slow:base-9001-disk-0,size=3584M" }, v1alpha1.CloneLinked, `the disk scsi0 of template 9001 is on the storage "slow", not on "local-lvm"`},
		"elsewhere-ful": {func(f *fakeProxmox) { f.vms[9001].cfg["scsi0"] = "slow:base-9001-disk-0,size=3584M" }, v1alpha1.CloneFull, ""},
		"cdrom":         {func(f *fakeProxmox) { f.vms[9001].cfg["ide2"] = "slow:vm-9001-cloudinit,media=cdrom" }, v1alpha1.CloneLinked, ""},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			tt.change(pve)
			cic := validCloudInitConfig("linked-check-" + name)
			cic.Spec.CloneMode = tt.mode
			create(t, cic)
			if err := reconcileOnce(t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}, cic.Name); err != nil {
				t.Fatal(err)
			}
			if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(cic), cic); err != nil {
				t.Fatal(err)
			}
			c := condition(t, cic.Status.Conditions, v1alpha1.ConditionReady)
			if (c.Status == metav1.ConditionTrue) != (tt.want == "") || !strings.Contains(c.Message, tt.want) {
				t.Errorf("Ready = %+v, want %q", c, tt.want)
			}
		})
	}
}

// replaced returns a VMTemplate whose old template is due to be deleted.
func replaced(t *testing.T, name string) (tt *templateTest, old int) {
	tt = newTemplateTest(t, name, nil)
	old = int(tt.pass(12).Status.Templates[0].VMID)
	tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = sumB })
	tt.want(tt.pass(12), v1alpha1.ReasonReady)
	return tt, old
}

func addClone(f *fakeProxmox, vmid, of int) {
	disk := strings.ReplaceAll("local-lvm:base-OLD-disk-0/vm-5000-disk-0,size=8G", "OLD", strconv.Itoa(of))
	f.vms[vmid] = &fakeVM{vmid: vmid, node: "pve1", pool: testPool, cfg: proxmox.VMConfig{"name": "clone-" + strconv.Itoa(vmid), "scsi0": disk}}
}

func TestTemplateWithLinkedClones(t *testing.T) {
	tt, old := replaced(t, "tpl-linked")
	addClone(tt.pve, 5000, old)
	addClone(tt.pve, 5001, old*10) // of another template, whose ID begins the same
	tt.now = tt.now.Add(supersededFor)
	vmt := tt.pass(3)
	tt.want(vmt, v1alpha1.ReasonReady)
	i := slices.IndexFunc(vmt.Status.Templates, func(b v1alpha1.BuiltTemplate) bool { return int(b.VMID) == old })
	if i < 0 || !strings.HasSuffix(vmt.Status.Templates[i].Message, "linked clone of it: clone-5000") || tt.count("DeleteVM") != 0 {
		t.Fatalf("templates = %+v, %d deletes; want the old one kept", vmt.Status.Templates, tt.count("DeleteVM"))
	}

	// It doesn't know whether there is a clone: nothing is deleted.
	tt.pve.before = func(call string) {
		if strings.HasPrefix(call, "VMConfig 5000") {
			tt.pve.err = errors.New("timeout")
		} else {
			tt.pve.err = nil
		}
	}
	_, _ = tt.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: tt.name}})
	tt.pve.before, tt.pve.err = nil, nil
	if tt.count("DeleteVM") != 0 {
		t.Fatal("deleted without knowing whether a VM needs it")
	}

	delete(tt.pve.vms, 5000)
	tt.pass(4)
	if tt.pve.vms[old] != nil {
		t.Error("the old template stays without clones")
	}
}

// The image changes when a template can be cloned already, but isn't Ready yet. It loses its name, so
// that its clones are outdated: otherwise it would wait for them for good.
func TestTemplateReplacedBeforeReady(t *testing.T) {
	tt := newTemplateTest(t, "tpl-early", nil)
	for range 12 {
		if tt.count("ConvertToTemplate") == 0 {
			tt.pass(1)
		}
	}
	b := tt.get().Status.Templates[0]
	old := tt.pve.vms[int(b.VMID)]
	if b.Phase == v1alpha1.TemplatePhaseReady || !old.template || old.cfg["name"] != tt.name {
		t.Fatalf("the template is %+v, %v", b, old.cfg)
	}
	addClone(tt.pve, 5000, old.vmid)
	tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = sumB })
	tt.pass(2)
	tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = sumA }) // it must not come back
	vmt := tt.pass(12)
	tt.want(vmt, v1alpha1.ReasonReady)
	for _, b := range vmt.Status.Templates {
		if b.Phase == v1alpha1.TemplatePhaseReady && tt.pve.vms[int(b.VMID)].cfg["name"] != tt.name {
			t.Errorf("template %d is Ready, but named %s", b.VMID, tt.pve.vms[int(b.VMID)].cfg["name"])
		}
	}
	tt.now = tt.now.Add(supersededFor)
	tt.pass(2)
	if name := old.cfg["name"]; name != tt.name+oldSuffix || tt.pve.vms[old.vmid] == nil {
		t.Errorf("the old template is named %s, and is there: %v", name, tt.pve.vms[old.vmid] != nil)
	}
	delete(tt.pve.vms, 5000)
	tt.pass(4)
	if tt.pve.vms[old.vmid] != nil {
		t.Error("the old template stays without clones")
	}
}

// A VM on an offline node can't be read, and doesn't keep a template for good.
func TestTemplateCloneOffline(t *testing.T) {
	tt, old := replaced(t, "tpl-linked-off")
	addClone(tt.pve, 5000, old+1000)
	tt.pve.vms[5000].node = "pve3"
	tt.pve.nodes[2].Status = "offline"
	tt.pve.before = func(call string) {
		if strings.HasPrefix(call, "VMConfig 5000") {
			t.Error("asked for a VM on an offline node")
		}
	}
	tt.now = tt.now.Add(supersededFor)
	tt.pass(4)
	if tt.pve.vms[old] != nil {
		t.Error("the old template stays")
	}
}

// Proxmox knows of clones that the operator can't see. It isn't asked again and again.
func TestTemplateClonedElsewhere(t *testing.T) {
	tt, old := replaced(t, "tpl-linked-out")
	tt.pve.baseInUse = true
	tt.now = tt.now.Add(supersededFor)
	vmt := tt.pass(10)
	tt.want(vmt, v1alpha1.ReasonReady)
	if n := tt.count("DeleteVM"); n != 1 || tt.pve.vms[old] == nil {
		t.Fatalf("%d deletes, want 1; templates = %+v", n, vmt.Status.Templates)
	}
	i := slices.IndexFunc(vmt.Status.Templates, func(b v1alpha1.BuiltTemplate) bool { return int(b.VMID) == old })
	if vmt.Status.Templates[i].Message != linkedElsewhere {
		t.Errorf("message = %q", vmt.Status.Templates[i].Message)
	}
	tt.pve.baseInUse = false
	tt.now = tt.now.Add(supersededFor)
	tt.pass(4)
	if tt.pve.vms[old] != nil {
		t.Error("the old template stays")
	}
}

// The same when the VMTemplate itself is deleted.
func TestTemplateDeletedClonedElsewhere(t *testing.T) {
	tt := newTemplateTest(t, "tpl-linked-del", nil)
	tt.pass(12)
	tt.pve.baseInUse = true
	if err := k8sClient.Delete(context.Background(), tt.get()); err != nil {
		t.Fatal(err)
	}
	if vmt := tt.pass(10); tt.count("DeleteVM") != 1 || vmt.Status.Templates[0].Message != linkedElsewhere {
		t.Fatalf("%d deletes, want 1; templates = %+v", tt.count("DeleteVM"), vmt.Status.Templates)
	}
	tt.pve.baseInUse = false
	tt.now = tt.now.Add(supersededFor)
	if vmt := tt.pass(5); vmt.Name != "" {
		t.Errorf("still there: %+v", vmt.Status)
	}
}
