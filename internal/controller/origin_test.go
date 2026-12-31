package controller

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func hashInput() (*v1alpha1.VMNodePool, *v1alpha1.CloudInitConfig) {
	np := &v1alpha1.VMNodePool{Spec: v1alpha1.VMNodePoolSpec{VM: v1alpha1.VMSpec{
		Cores: 2, Memory: resource.MustParse("4Gi"), DiskSize: ptr(resource.MustParse("20Gi")), CPUType: "host", StartOnBoot: ptr(true),
	}}}
	cic := &v1alpha1.CloudInitConfig{Spec: v1alpha1.CloudInitConfigSpec{
		Template: v1alpha1.TemplateSelector{Name: "ubuntu"}, Storage: "a", ISOStorage: "b", Network: v1alpha1.VMNetworkSpec{NetworkSpec: v1alpha1.NetworkSpec{Bridge: "vmbr0"}},
		User: "me", SSHAuthorizedKeys: []string{"ssh-ed25519 A"}, UserData: "#cloud-config\n", InstallGuestAgent: ptr(true),
	}}
	return np, cic
}

// A longer range of static addresses is no reason to replace VMs, another gateway is one.
func TestConfigHashStaticAddresses(t *testing.T) {
	key := bytes.Repeat([]byte{1}, hashKeySize)
	hash := func(address, gateway string) string {
		np, cic := hashInput()
		cic.Spec.Network.IPv4 = &v1alpha1.IPv4Spec{Addresses: []string{address}, Prefix: 24, Gateway: gateway}
		h := configHash(key, np, poolSize(np), cic)
		if cic.Spec.Network.IPv4.Addresses == nil {
			t.Error("the CloudInitConfig was changed")
		}
		return h
	}
	withExtra := func(bridge, address string) string {
		np, cic := hashInput()
		cic.Spec.ExtraNetworks = []v1alpha1.ExtraNetworkSpec{extraNetwork(bridge, address)}
		h := configHash(key, np, poolSize(np), cic)
		if cic.Spec.ExtraNetworks[0].IPv4.Addresses == nil {
			t.Error("the CloudInitConfig was changed")
		}
		return h
	}
	if withExtra("vmbr1", "198.51.100.1") != withExtra("vmbr1", "198.51.100.2") || withExtra("vmbr1", "198.51.100.1") == withExtra("vmbr2", "198.51.100.1") {
		t.Error("the hash must depend on an extra network, but not on its range")
	}
	base := hash("192.0.2.10", "192.0.2.1")
	if hash("192.0.2.10-192.0.2.20", "192.0.2.1") != base {
		t.Error("another range gives another hash")
	}
	if hash("192.0.2.10", "192.0.2.2") == base {
		t.Error("another gateway gives the same hash")
	}
}

func TestConfigHash(t *testing.T) {
	key := bytes.Repeat([]byte{1}, hashKeySize)
	np, cic := hashInput()
	base := configHash(key, np, poolSize(np), cic)
	// A new version of the operator must not give existing configurations another hash: all
	// VMs would look out of date.
	if want := "60b624ce1e26"; base != want {
		t.Errorf("hash = %s, want %s", base, want)
	}
	if configHash(bytes.Repeat([]byte{2}, hashKeySize), np, poolSize(np), cic) == base {
		t.Error("the hash doesn't depend on the key")
	}
	for name, tt := range map[string]struct {
		change func(*v1alpha1.VMNodePool, *v1alpha1.CloudInitConfig)
		same   bool
	}{
		"cores": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) { np.Spec.VM.Cores = 4 }, false},
		"pci devices": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			np.Spec.VM.PCIDevices = []v1alpha1.PCIDevice{{Mapping: "gpu"}}
		}, false},
		"memory": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			np.Spec.VM.Memory = resource.MustParse("8Gi")
		}, false},
		"disk":     {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) { np.Spec.VM.DiskSize = nil }, false},
		"firewall": {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.Firewall = &v1alpha1.Firewall{} }, false},
		"extra disk": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			np.Spec.VM.ExtraDisks = []v1alpha1.ExtraDisk{extraDisk("data", "")}
		}, false},
		"cpu type": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) { np.Spec.VM.CPUType = "" }, false},
		"onboot":   {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) { np.Spec.VM.StartOnBoot = ptr(false) }, false},
		"template": {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.Template.Name = "debian" }, false},
		"storage":  {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.Storage = "c" }, false},
		"network":  {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.Network.VLAN = ptr(int32(5)) }, false},
		"static addresses": {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) {
			c.Spec.Network.IPv4 = &v1alpha1.IPv4Spec{Addresses: []string{"192.0.2.10"}, Prefix: 24, Gateway: "192.0.2.1"}
		}, false},
		"user":        {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.User = "" }, false},
		"SSH keys":    {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.SSHAuthorizedKeys = nil }, false},
		"user data":   {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.UserData += "a: b\n" }, false},
		"guest agent": {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.InstallGuestAgent = ptr(false) }, false},

		"same memory, written otherwise": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			np.Spec.VM.Memory = resource.MustParse("4096Mi")
		}, true},
		"same disk, written otherwise": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			np.Spec.VM.DiskSize = ptr(resource.MustParse("20480Mi"))
		}, true},
		"replicas":  {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) { np.Spec.Replicas = ptr(int32(9)) }, true},
		"placement": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) { np.Spec.Placement.Nodes = []string{"pve1"} }, true},
		"weights": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) {
			np.Spec.Placement.Weights = map[string]v1alpha1.NodeWeight{"pve1": 2}
		}, true},
		"tags":        {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.Tags = []string{"x"} }, true},
		"pool's tags": {func(np *v1alpha1.VMNodePool, _ *v1alpha1.CloudInitConfig) { np.Spec.VM.Tags = []string{"x"} }, true},
		"ISO storage": {func(_ *v1alpha1.VMNodePool, c *v1alpha1.CloudInitConfig) { c.Spec.ISOStorage = "x" }, true},
	} {
		np, cic := hashInput()
		tt.change(np, cic)
		if same := configHash(key, np, poolSize(np), cic) == base; same != tt.same {
			t.Errorf("%s: same hash = %v, want %v", name, same, tt.same)
		}
	}
}

func TestOriginOf(t *testing.T) {
	origin := map[string]string{v1alpha1.ConfigHashAnnotation: "abc", v1alpha1.CreatedByAnnotation: "v1.2.3", v1alpha1.TemplateAnnotation: "ubuntu (9000)"}
	desc := description("c", "np", origin)
	if got := originOf(desc); !maps.Equal(got, origin) {
		t.Errorf("origin = %v, want %v", got, origin)
	}
	if !ownedBy(desc, "c", "np") || ownedBy(desc, "c", "other") || ownedBy(desc, "other", "np") {
		t.Error("ownedBy is wrong for a description with an origin")
	}
	if got := originOf(description("c", "np", nil)); len(got) != 0 {
		t.Errorf("origin of a VM of an earlier version = %v", got)
	}
	// People can edit descriptions: nothing but short values of the known keys is copied.
	edited := "pvekit.dev/paused: true\n" + v1alpha1.CreatedByAnnotation + ": " + strings.Repeat("x", maxOriginValue+1)
	if got := originOf(edited); len(got) != 0 {
		t.Errorf("origin of an edited description = %v", got)
	}
}

// A VM's node says what the VM was built from, also after its configuration changed.
func TestNodeOrigin(t *testing.T) {
	pve, r, node := drainSetup(t, "origin")
	r.LabelNodes, r.ResyncPeriod = true, 10*time.Minute
	now := time.Now()
	r.Now = func() time.Time { return now }
	annotations := func() map[string]string {
		t.Helper()
		var n corev1.Node
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: node.Name}, &n); err != nil {
			t.Fatal(err)
		}
		return n.Annotations
	}
	mustReconcile(t, r, "origin")
	first := annotations()
	hash := first[v1alpha1.ConfigHashAnnotation]
	if len(hash) != 12 || first[v1alpha1.CreatedByAnnotation] != "v0.0.0-test" {
		t.Errorf("annotations = %v", first)
	}
	if tpl := first[v1alpha1.TemplateAnnotation]; !strings.HasSuffix(tpl, " (9000)") && !strings.HasSuffix(tpl, " (9001)") || strings.HasPrefix(tpl, " ") {
		t.Errorf("template = %q, want its name and VMID", tpl)
	}

	// Another size and another version of the operator: only the new VM shows them.
	np := getNodePool(t, "origin")
	old := np.Status.VMs[0]
	np.Spec.VM.Cores++
	np.Spec.Replicas = ptr(int32(2))
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
	r.Version = "v0.0.1-test"
	for range 4 {
		now = now.Add(r.ResyncPeriod)
		mustReconcile(t, r, "origin")
	}
	if got := annotations(); !maps.Equal(got, first) {
		t.Errorf("annotations of the old node = %v, want %v", got, first)
	}
	for _, e := range getNodePool(t, "origin").Status.VMs {
		got := originOf(pve.vms[int(e.VMID)].cfg["description"])
		if isOld := e.VMID == old.VMID; (got[v1alpha1.ConfigHashAnnotation] == hash) != isOld || (got[v1alpha1.CreatedByAnnotation] == "v0.0.0-test") != isOld {
			t.Errorf("origin of VM %s (old: %v) = %v", e.Name, isOld, got)
		}
	}
}

// Without a usable key, VMs are created all the same.
func TestOriginWithoutKey(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "origin-damaged-key"}}
	create(t, ns)
	r.Namespace = ns.Name
	create(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns.Name, Name: hashKeySecret}, StringData: map[string]string{hashKeyField: "short"}})
	cic := readyConfig(t, pve, "origin-nokey-config", nil)
	nodePool := validVMNodePool("origin-nokey", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	mustReconcile(t, r, nodePool.Name)
	vms := getNodePool(t, nodePool.Name).Status.VMs
	if len(vms) != 1 || pve.vms[int(vms[0].VMID)] == nil {
		t.Fatalf("status.vms = %+v, want one VM that exists", vms)
	}
	got := originOf(pve.vms[int(vms[0].VMID)].cfg["description"])
	if got[v1alpha1.ConfigHashAnnotation] != "" || got[v1alpha1.TemplateAnnotation] == "" {
		t.Errorf("origin = %v, want a template and no hash", got)
	}
}

// A VM without a hash would never be outdated, so none is created while the key can't be read.
func TestOriginKeyUnread(t *testing.T) {
	const name = "origin-unread"
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	broken := true
	flaky := flakyClient{k8sClient, func(what string, obj any) (error, error) {
		if _, ok := obj.(*corev1.Secret); ok && broken {
			return errors.New("no answer"), nil
		}
		return nil, nil
	}}
	r.Client, r.Reader = flaky, flaky
	nodePool := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	if err := reconcileOnce(t, r, name); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("the first pass returned %v", err)
	}
	if vms := getNodePool(t, name).Status.VMs; len(vms) != 0 {
		t.Fatalf("status.vms = %+v, want none", vms)
	}
	broken = false
	mustReconcile(t, r, name)
	vms := getNodePool(t, name).Status.VMs
	if len(vms) != 1 {
		t.Fatalf("status.vms = %+v, want one VM", vms)
	}
	if got := originOf(pve.vms[int(vms[0].VMID)].cfg["description"]); got[v1alpha1.ConfigHashAnnotation] == "" {
		t.Errorf("origin = %v, want a hash", got)
	}
}
