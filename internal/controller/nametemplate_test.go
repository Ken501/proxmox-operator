package controller

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestGenerateName(t *testing.T) {
	const random = "[" + suffixChars + "]{5}"
	long := strings.Repeat("n", 60)
	for _, tt := range []struct{ prefix, template, config, node, want, wantErr string }{
		{want: "workers-" + random},
		{prefix: "batch", want: "batch-" + random},
		{template: "{pool}-{random}", want: "workers-" + random},
		{template: "{proxmoxNode}-worker-{vmid}", want: "pve1-worker-112"},
		{template: "{config}-{cpu}c-{memory}m-{random}", want: "ubuntu-4c-8192m-" + random},
		{template: "{vmid}{vmid}", want: "112112"},
		{template: "{config}-{random}", config: "ubuntu.24.04", want: "ubuntu-24-04-" + random},
		{template: "{proxmoxNode}-{random}", node: "PVE_1.", want: "pve-1-" + random},
		{template: "{proxmoxNode}{vmid}", node: long, want: long + "112"},
		{template: "{proxmoxNode}-{vmid}", node: long, wantErr: "64 characters; at most 63"},
		{template: "{ip}-worker-{random}", want: "vm112-worker-" + random},
		{template: "{ip}", want: "vm112"},
		{template: "{ip}{proxmoxNode}", node: long[:24], want: "vm112" + long[:24]},
		{template: "{ip}{proxmoxNode}", node: long[:25], wantErr: "64 characters with an IPv6 address"},
	} {
		np := &v1alpha1.VMNodePool{ObjectMeta: metav1.ObjectMeta{Name: "workers"}}
		np.Spec.VMNamePrefix, np.Spec.VMNameTemplate = tt.prefix, tt.template
		np.Spec.VM = v1alpha1.VMSpec{Cores: 4, Memory: resource.MustParse("8Gi")}
		np.Spec.CloudInitConfigRef.Name = "ubuntu"
		if tt.config != "" {
			np.Spec.CloudInitConfigRef.Name = tt.config
		}
		node := "pve1"
		if tt.node != "" {
			node = tt.node
		}
		got, pattern, err := generateName(np, node, 112, poolSize(np))
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("%q: error = %v, want %q", tt.template, err, tt.wantErr)
			}
			continue
		}
		if strings.Contains(tt.template, "{ip}") != (pattern != "") {
			t.Errorf("%q: pattern = %q", tt.template, pattern)
		}
		if err != nil || !regexp.MustCompile("^"+tt.want+"$").MatchString(got) {
			t.Errorf("%q: name = %q, %v; want %s", tt.template, got, err, tt.want)
		}
	}
}

// What a template can contain is documented, with what it means.
func TestNamePlaceholdersDocumented(t *testing.T) {
	docs, err := os.ReadFile("../../docs/concepts/vmnodepool.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, placeholder := range append([]string{randomPlaceholder, ipPlaceholder}, slices.Sorted(maps.Keys(namePlaceholders))...) {
		if !strings.Contains(string(docs), "| `"+placeholder+"` |") {
			t.Errorf("%s isn't in the table of docs/concepts/vmnodepool.md", placeholder)
		}
	}
}

func TestVMNameTemplate(t *testing.T) {
	forgetVMs(t)
	pve := newFakeProxmox()
	pve.instantClone = true
	cic := readyConfig(t, pve, "name-template-config", nil)
	np := validVMNodePool("name-template", cic.Name)
	np.Spec.Replicas = ptr(int32(3))
	np.Spec.VMNames = []string{"first"}
	np.Spec.VMNameTemplate = "{proxmoxNode}-{vmid}"
	create(t, np)
	pass := func(n int) v1alpha1.VMNodePool {
		t.Helper()
		for range n { // each time as if by a replica that has just taken over
			mustReconcile(t, newNodePoolReconciler(pve), np.Name)
		}
		return getNodePool(t, np.Name)
	}
	got := pass(12)
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
	listed := 0
	for _, e := range got.Status.VMs {
		if e.Name == "first" {
			listed++
		} else if want := e.Node + "-" + strconv.Itoa(int(e.VMID)); e.Name != want {
			t.Errorf("name = %s, want %s", e.Name, want)
		}
		if name := pve.vms[int(e.VMID)].cfg["name"]; name != e.Name {
			t.Errorf("VM %d is called %s in Proxmox, and %s in the status", e.VMID, name, e.Name)
		}
	}
	if listed != 1 || len(got.Status.VMs) != 3 {
		t.Errorf("VMs = %+v, want one called first and two others", got.Status.VMs)
	}
}

// A name that is taken or too long stops the pool with a message, and not the operator.
func TestVMNameTemplateImpossible(t *testing.T) {
	for name, tt := range map[string]struct{ template, message string }{
		"taken": {"x{vmid}", "which another VM has; add {random}"},
		"long":  {strings.Repeat("x", 60) + "-{random}", "has 66 characters; at most 63 are allowed"},
	} {
		forgetVMs(t)
		pve := newFakeProxmox()
		pve.instantClone = true
		for id := range 1000 { // whatever VMID comes next, its name is taken
			other := 100000 + id
			pve.vms[other] = &fakeVM{vmid: other, node: "pve1", pool: testPool, cfg: proxmox.VMConfig{"name": "x" + strconv.Itoa(id+100)}}
		}
		cic := readyConfig(t, pve, "name-"+name+"-config", nil)
		np := validVMNodePool("name-"+name, cic.Name)
		np.Spec.Replicas = ptr(int32(1))
		np.Spec.VMNameTemplate = tt.template
		create(t, np)
		for range 4 {
			mustReconcile(t, newNodePoolReconciler(pve), np.Name)
		}
		got := getNodePool(t, np.Name)
		expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonLimitReached)
		if m := readyMessage(got); !strings.Contains(m, tt.message) || len(got.Status.VMs) != 0 {
			t.Errorf("%s: message = %q, VMs = %v; want %q and none", name, m, got.Status.VMs, tt.message)
		}
	}
}
