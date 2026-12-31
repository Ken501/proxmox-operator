package controller

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestMarkOutdated(t *testing.T) {
	ctx := context.Background()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "outdated-key"}}
	create(t, ns)
	key := bytes.Repeat([]byte{7}, hashKeySize)
	create(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns.Name, Name: hashKeySecret}, Data: map[string][]byte{hashKeyField: key}})

	// VMIDs that no other test uses: all tests share the VMTemplates.
	const tpl, tpl2 = 770001, 770002
	created := metav1.NewTime(time.Now().Add(-time.Hour).Truncate(time.Second))
	configuration, template := v1alpha1.OutdatedConfiguration, v1alpha1.OutdatedTemplate
	guest := func(vmid int64, name, node string, isTemplate int) proxmox.Resource {
		return proxmox.Resource{Type: "qemu", VMID: proxmox.Int(vmid), Name: name, Node: node, Template: proxmox.Int(isTemplate)}
	}
	vmt := &v1alpha1.VMTemplate{ObjectMeta: metav1.ObjectMeta{Name: "outdated"}, Spec: v1alpha1.VMTemplateSpec{
		Image:   v1alpha1.TemplateImage{URL: "https://example.com/a.img", Checksum: "sha256:" + strings.Repeat("a", 64)},
		Storage: "disks", ImageStorage: "images",
	}}
	create(t, vmt)
	const pool = "outdated-marks"
	create(t, versionedConfig(pool, &v1alpha1.NodeVersions{Kubernetes: "1.36.1"}))
	templates := func(list ...v1alpha1.BuiltTemplate) {
		t.Helper()
		vmt.Status.Templates = list
		if err := k8sClient.Status().Update(ctx, vmt); err != nil {
			t.Fatal(err)
		}
	}
	built := func(since time.Time, phase v1alpha1.TemplatePhase) {
		t.Helper()
		templates(v1alpha1.BuiltTemplate{Node: "pve1", VMID: tpl, Checksum: "x", Phase: phase, Since: &metav1.Time{Time: since}})
	}

	for _, tc := range []struct {
		name   string
		change func(p *pass)
		before []v1alpha1.OutdatedReason
		want   []v1alpha1.OutdatedReason
	}{
		{name: "nothing changed", change: func(*pass) {}},
		{name: "changed back", change: func(*pass) {}, before: []v1alpha1.OutdatedReason{configuration}},
		{name: "user data", change: func(p *pass) { p.cic.Spec.UserData += "a: b\n" }, want: []v1alpha1.OutdatedReason{configuration}},
		{name: "cores", change: func(p *pass) { p.nodePool.Spec.VM.Cores++ }, want: []v1alpha1.OutdatedReason{configuration}},
		{name: "only what makes no other VM", change: func(p *pass) {
			p.cic.Spec.Tags, p.cic.Spec.ISOStorage = []string{"x"}, "x"
			p.nodePool.Spec.Replicas = ptr(int32(5))
		}},
		{name: "another size is preferred, the VM's is still allowed", change: func(p *pass) {
			old := p.nodePool.Spec.VM
			p.nodePool.Spec.VM.Cores = 8
			p.nodePool.Spec.Scaling = &v1alpha1.Scaling{PendingPods: true, Sizes: []v1alpha1.VMSize{{Cores: old.Cores, Memory: old.Memory}}}
		}},
		{name: "resized by hand", change: func(p *pass) {
			p.nodePool.Status.VMs[0].Cores, p.nodePool.Status.VMs[0].Memory = 16, ptr(resource.MustParse("64Gi"))
		}},
		{name: "template is gone", change: func(p *pass) { p.guests = []proxmox.Resource{guest(tpl2, "ubuntu", "pve1", 1)} }, want: []v1alpha1.OutdatedReason{template}},
		{name: "template was renamed", change: func(p *pass) {
			p.guests = []proxmox.Resource{guest(tpl, "ubuntu-old", "pve1", 1), guest(tpl2, "ubuntu", "pve1", 1)}
		}, want: []v1alpha1.OutdatedReason{template}},
		{name: "template and configuration", change: func(p *pass) {
			p.guests = []proxmox.Resource{guest(tpl2, "ubuntu", "pve1", 1)}
			p.cic.Spec.User = "other"
		}, want: []v1alpha1.OutdatedReason{configuration, template}},
		{name: "a second template with the name", change: func(p *pass) { p.guests = append(p.guests, guest(tpl2, "ubuntu", "pve2", 1)) }},
		{name: "the template's node is offline", change: func(p *pass) {
			p.guests = []proxmox.Resource{guest(tpl, "", "pve2", 0), guest(tpl2, "ubuntu", "pve1", 1)}
		}},
		{name: "no template is visible", change: func(p *pass) { p.guests = nil }},
		{name: "built again with the same VMID", change: func(*pass) { built(created.Add(time.Minute), v1alpha1.TemplatePhaseReady) }, want: []v1alpha1.OutdatedReason{template}},
		{name: "built before the VM", change: func(*pass) { built(created.Add(-time.Minute), v1alpha1.TemplatePhaseReady) }},
		{name: "about to be deleted", change: func(*pass) { built(created.Add(time.Minute), v1alpha1.TemplatePhaseDeleting) }},
		{name: "made with a lost key", change: func(p *pass) {
			p.cic.Spec.UserData += "a: b\n"
			p.vms[1].cfg["description"] = description("c", "np", map[string]string{v1alpha1.ConfigHashAnnotation: "abc", descHashKey: "12345678"})
		}},
		{name: "recorded before keys had an ID", change: func(p *pass) {
			p.vms[1].cfg["description"] = description("c", "np", map[string]string{v1alpha1.ConfigHashAnnotation: "abc"})
		}, want: []v1alpha1.OutdatedReason{configuration}},
		{name: "nothing recorded", change: func(p *pass) {
			p.cic.Spec.UserData += "a: b\n"
			p.vms[1].cfg["description"] = description("c", "np", nil)
		}},
		{name: "configuration isn't ready", change: func(p *pass) { p.cic = nil }, before: []v1alpha1.OutdatedReason{template}, want: []v1alpha1.OutdatedReason{template}},
		{name: "VM can't be read", change: func(p *pass) { p.vms = map[int]*observedVM{2: {}} }, before: []v1alpha1.OutdatedReason{template}, want: []v1alpha1.OutdatedReason{template}},
		{name: "another version, and its node can't be found", change: func(*pass) {}, before: []v1alpha1.OutdatedReason{v1alpha1.OutdatedVersions}, want: []v1alpha1.OutdatedReason{v1alpha1.OutdatedVersions}},
		{name: "key can't be read", change: func(p *pass) { p.Namespace, p.Reader = "outdated-none", noReader{k8sClient} }, before: []v1alpha1.OutdatedReason{template}, want: []v1alpha1.OutdatedReason{template}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			templates()
			np, cic := hashInput()
			np.Name = pool
			np.Status.VMs = []v1alpha1.VMStatus{
				{Name: "a", VMID: 1, Phase: v1alpha1.VMPhaseReady, CreatedAt: &created, Outdated: tc.before},
				{Name: "b", VMID: 3, Phase: v1alpha1.VMPhaseDeleting, Outdated: []v1alpha1.OutdatedReason{configuration}},
			}
			p := &pass{
				VMNodePoolReconciler: &VMNodePoolReconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns.Name, Version: "v1", ServerVersion: func() (string, error) { return "v1.36.1", nil }},
				nodePool:             np, cic: cic, templateNames: map[int32]string{tpl: "ubuntu"},
				nodes:  []proxmox.Resource{{Node: "pve1", Status: "online"}, {Node: "pve2", Status: "offline"}},
				guests: []proxmox.Resource{guest(tpl, "ubuntu", "pve1", 1)},
			}
			if err := p.readKey(ctx); err != nil {
				t.Fatal(err)
			}
			desc := description("c", "np", p.origin(v1alpha1.TemplateRef{Node: "pve1", VMID: tpl}, poolSize(np)))
			p.vms = map[int]*observedVM{1: {cfg: proxmox.VMConfig{"description": desc}}}
			tc.change(p)
			p.markOutdated(ctx)
			if got := np.Status.VMs[0].Outdated; !slices.Equal(got, tc.want) {
				t.Errorf("outdated = %v, want %v", got, tc.want)
			}
			if got, want := np.Status.OutdatedVMs, int32(min(len(tc.want), 1)); got != want {
				t.Errorf("outdatedVMs = %d, want %d: VMs that are going don't count", got, want)
			}
		})
	}
}

// noReader can't read anything.
type noReader struct{ client.Reader }

func (noReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return context.DeadlineExceeded
}

// The whole way: a VM becomes outdated when its pool changes, a new one isn't, and nothing is
// replaced.
func TestOutdatedVMs(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "outdated-config", nil)
	nodePool := validVMNodePool("outdated", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, "outdated")
	}
	np := getNodePool(t, "outdated")
	if len(np.Status.VMs) != 1 || np.Status.OutdatedVMs != 0 || len(np.Status.VMs[0].Outdated) != 0 {
		t.Fatalf("status = %+v, want one VM that is up to date", np.Status)
	}
	old := np.Status.VMs[0].VMID
	np.Spec.VM.Cores++
	np.Spec.Replicas = ptr(int32(2))
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		mustReconcile(t, r, "outdated")
	}
	np = getNodePool(t, "outdated")
	if len(np.Status.VMs) != 2 || np.Status.OutdatedVMs != 1 {
		t.Fatalf("status = %+v, want two VMs, one of them outdated", np.Status)
	}
	for _, e := range np.Status.VMs {
		if (len(e.Outdated) == 1) != (e.VMID == old) || e.Phase != v1alpha1.VMPhaseReady {
			t.Errorf("VM %d (the old one is %d) = %+v", e.VMID, old, e)
		}
	}
}
