package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// fakeFirewalls are the firewalls of the fake Proxmox, by path.
type fakeFirewalls struct {
	firewalls   map[string]*fakeFirewall
	firewallErr map[string]error // method → its error
	fwCalls     []string
}

type fakeFirewall struct {
	options proxmox.FirewallOptions
	rules   []proxmox.FirewallRule
	version int
}

func (f *fakeFirewalls) firewall(method, path string) (*fakeFirewall, error) {
	f.fwCalls = append(f.fwCalls, method+" "+path)
	if f.firewalls == nil {
		f.firewalls = map[string]*fakeFirewall{}
	}
	if f.firewalls[path] == nil {
		f.firewalls[path] = &fakeFirewall{}
	}
	return f.firewalls[path], f.firewallErr[method]
}

func (f *fakeFirewalls) FirewallOptions(_ context.Context, path string) (proxmox.FirewallOptions, error) {
	fw, err := f.firewall("options", path)
	return fw.options, err
}

func (f *fakeFirewalls) SetFirewallOptions(_ context.Context, path string, o proxmox.FirewallOptions) error {
	fw, err := f.firewall("set", path)
	if err == nil {
		fw.options = o
	}
	return err
}

func (f *fakeFirewalls) FirewallRules(_ context.Context, path string) ([]proxmox.FirewallRule, error) {
	fw, err := f.firewall("rules", path)
	rules := slices.Clone(fw.rules)
	for i := range rules {
		rules[i].Pos, rules[i].Digest = proxmox.Int(i), fmt.Sprint(fw.version)
	}
	return rules, err
}

func (f *fakeFirewalls) AddFirewallRule(_ context.Context, path string, r proxmox.FirewallRule) error {
	fw, err := f.firewall("add", path)
	if err == nil {
		fw.rules, fw.version = append([]proxmox.FirewallRule{r}, fw.rules...), fw.version+1
	}
	return err
}

func (f *fakeFirewalls) DeleteFirewallRule(_ context.Context, path string, r proxmox.FirewallRule) error {
	fw, err := f.firewall("delete", path)
	if err != nil {
		return err
	}
	if r.Digest != fmt.Sprint(fw.version) {
		return errors.New("detected modified configuration - file changed by other user? Try again.")
	}
	fw.rules, fw.version = slices.Delete(fw.rules, int(r.Pos), int(r.Pos)+1), fw.version+1
	return nil
}

func (fw *fakeFirewall) comments() string {
	var cs []string
	for _, r := range fw.rules {
		cs = append(cs, r.Comment)
	}
	return strings.Join(cs, ", ")
}

func workersFirewall() *v1alpha1.Firewall {
	return &v1alpha1.Firewall{DefaultIn: v1alpha1.FirewallDrop, DefaultOut: v1alpha1.FirewallAccept, Rules: []v1alpha1.FirewallRule{
		{Direction: v1alpha1.FirewallIn, Action: v1alpha1.FirewallAccept, Protocol: "tcp", Ports: []string{"22", "30000-32767"}, Peers: []string{"192.0.2.0/24", "198.51.100.7"}, Comment: "ssh"},
		{Direction: v1alpha1.FirewallOut, Action: v1alpha1.FirewallReject, Peers: []string{"203.0.113.0/24"}},
	}}
}

func TestFirewallRules(t *testing.T) {
	got, err := firewallRules(workersFirewall())
	want := []proxmox.FirewallRule{
		{Type: "in", Action: "ACCEPT", Enable: 1, Proto: "tcp", Dport: "22,30000:32767", Source: "192.0.2.0/24,198.51.100.7", Comment: "pvekit: ssh"},
		{Type: "out", Action: "REJECT", Enable: 1, Dest: "203.0.113.0/24", Comment: "pvekit"},
	}
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("rules = %+v, %v, want %+v", got, err, want)
	}
	for name, tt := range map[string]struct {
		ports, peers []string
		want         string
	}{
		"port 0":     {[]string{"0"}, nil, `ports: "0" isn't`},
		"port":       {[]string{"70000"}, nil, `ports: "70000" isn't`},
		"range":      {[]string{"22", "90-80"}, nil, `ports: "90-80" isn't`},
		"range end":  {[]string{"80-70000"}, nil, `ports: "80-70000" isn't`},
		"address":    {nil, []string{"192.0.2.300"}, `peers: "192.0.2.300" isn't`},
		"host bits":  {nil, []string{"192.0.2.1/24"}, `peers: "192.0.2.1/24" isn't`},
		"alias":      {nil, []string{"+dc/management"}, `isn't an address`},
		"zone":       {nil, []string{"fe80::1%eth0"}, `isn't an address`},
		"two worlds": {nil, []string{"192.0.2.1", "2001:db8::/32"}, `has IPv4 and IPv6`},
		"fine":       {[]string{"1-65535"}, []string{"2001:db8::1", "2001:db8:1::/48"}, ""},
	} {
		_, err := firewallRules(&v1alpha1.Firewall{Rules: []v1alpha1.FirewallRule{{}, {Ports: tt.ports, Peers: tt.peers}}})
		if (err == nil) != (tt.want == "") || err != nil && (!strings.Contains(err.Error(), tt.want) || !strings.HasPrefix(err.Error(), "firewall.rules[1]")) {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
	}
}

func firewallPool(t *testing.T, pve *fakeProxmox, name string, f *v1alpha1.Firewall) *VMNodePoolReconciler {
	t.Helper()
	pve.instantClone = true
	cic := readyConfig(t, pve, name, func(s *v1alpha1.CloudInitConfigSpec) {
		s.Firewall = f
		s.ExtraNetworks = []v1alpha1.ExtraNetworkSpec{extraNetwork("vmbr1", "198.51.100.10-198.51.100.20")}
	})
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas = ptr(int32(1))
	create(t, np)
	return newNodePoolReconciler(pve)
}

func (f *fakeProxmox) firewallOf(e v1alpha1.VMStatus) *fakeFirewall {
	fw, _ := f.firewall("test", proxmox.GuestFirewall(e.Node, "qemu", int64(e.VMID)))
	return fw
}

func changeFirewall(t *testing.T, pve *fakeProxmox, name string, change func(*v1alpha1.CloudInitConfig)) {
	t.Helper()
	var cic v1alpha1.CloudInitConfig
	if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: name}, &cic); err != nil {
		t.Fatal(err)
	}
	change(&cic)
	if err := k8sClient.Update(context.Background(), &cic); err != nil {
		t.Fatal(err)
	}
	if err := reconcileOnce(t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}, name); err != nil {
		t.Fatal(err)
	}
}

func TestFirewall(t *testing.T) {
	pve := newFakeProxmox()
	r := firewallPool(t, pve, "fw", workersFirewall())
	now := time.Now()
	r.Now = func() time.Time { return now }
	// It doesn't start without its firewall.
	pve.firewallErr = map[string]error{"set": errors.New("no space left")}
	for range 3 {
		_ = reconcileOnce(t, r, "fw")
	}
	vm := nodePoolNow(t, "fw").Status.VMs[0]
	if pve.vms[int(vm.VMID)].running || !strings.Contains(vm.Message, "setting up the firewall: setting the options: no space left") {
		t.Fatalf("VM = %+v, running %v", vm, pve.vms[int(vm.VMID)].running)
	}
	pve.firewallErr = nil
	for range 4 {
		mustReconcile(t, r, "fw")
	}
	vm = nodePoolNow(t, "fw").Status.VMs[0]
	fw, cfg := pve.firewallOf(vm), pve.vms[int(vm.VMID)].cfg
	if vm.Phase != v1alpha1.VMPhaseReady || fw.comments() != "pvekit: ssh, pvekit" || *fw.options.Enable != 1 || *fw.options.DHCP != 1 || *fw.options.NDP != 1 ||
		fw.options.PolicyIn != "DROP" || fw.options.PolicyOut != "ACCEPT" {
		t.Fatalf("VM = %+v, firewall = %+v", vm, fw)
	}
	if !strings.HasSuffix(cfg["net0"], ",firewall=1") || !strings.HasSuffix(cfg["net1"], ",firewall=1") {
		t.Errorf("net0 = %q, net1 = %q", cfg["net0"], cfg["net1"])
	}

	// Looking again and again asks nothing.
	mustReconcile(t, r, "fw")
	before := len(pve.fwCalls)
	mustReconcile(t, r, "fw")
	if len(pve.fwCalls) != before {
		t.Errorf("%d more requests with nothing changed", len(pve.fwCalls)-before)
	}

	// A change reaches the running VM. A rule that someone made by hand stays, last.
	fw.rules = append([]proxmox.FirewallRule{{Type: "in", Action: "DROP", Comment: "by hand"}}, fw.rules...)
	changeFirewall(t, pve, "fw", func(c *v1alpha1.CloudInitConfig) {
		c.Spec.Firewall.Rules = append(c.Spec.Firewall.Rules, v1alpha1.FirewallRule{Direction: "In", Action: "Accept", Protocol: "icmp", Comment: "ping"})
		c.Spec.Firewall.DefaultOut = v1alpha1.FirewallReject
	})
	mustReconcile(t, r, "fw")
	if fw.comments() != "pvekit: ssh, pvekit, pvekit: ping, by hand" || fw.options.PolicyOut != "REJECT" {
		t.Errorf("rules = %s, options = %+v", fw.comments(), fw.options)
	}

	// What someone changes in Proxmox is put back, in time.
	off := proxmox.Int(0)
	fw.rules[0].Source, fw.options.Enable = "", &off
	mustReconcile(t, r, "fw")
	if *fw.options.Enable != 0 {
		t.Error("looked again at once")
	}
	now = now.Add(firewallCheckEvery)
	mustReconcile(t, r, "fw")
	if *fw.options.Enable != 1 || fw.rules[0].Source == "" || len(fw.rules) != 4 {
		t.Errorf("firewall = %+v", fw)
	}

	// Fewer rules, and a failure on the way: the old ones stay until the new ones are there.
	changeFirewall(t, pve, "fw", func(c *v1alpha1.CloudInitConfig) { c.Spec.Firewall.Rules = c.Spec.Firewall.Rules[2:] })
	pve.firewallErr = map[string]error{"add": errors.New("no space left")}
	mustReconcile(t, r, "fw")
	vm = nodePoolNow(t, "fw").Status.VMs[0]
	if len(fw.rules) != 4 || vm.Phase != v1alpha1.VMPhaseReady || !strings.Contains(vm.Message, `adding the rule "pvekit: ping": no space left`) {
		t.Errorf("rules = %s, VM = %+v", fw.comments(), vm)
	}
	pve.firewallErr = nil
	mustReconcile(t, r, "fw")
	if len(fw.rules) != 4 {
		t.Error("tried again at once")
	}
	now = now.Add(firewallRetry)
	mustReconcile(t, r, "fw")
	if vm = nodePoolNow(t, "fw").Status.VMs[0]; fw.comments() != "pvekit: ping, by hand" || vm.Message != "" {
		t.Errorf("rules = %s, VM = %+v", fw.comments(), vm)
	}

	// The last rule goes, the first stays.
	changeFirewall(t, pve, "fw", func(c *v1alpha1.CloudInitConfig) {
		c.Spec.Firewall.Rules = append(c.Spec.Firewall.Rules, v1alpha1.FirewallRule{Direction: "In", Action: "Accept", Comment: "all"})
	})
	mustReconcile(t, r, "fw")
	if fw.comments() != "pvekit: ping, pvekit: all, by hand" {
		t.Errorf("rules = %s", fw.comments())
	}
	changeFirewall(t, pve, "fw", func(c *v1alpha1.CloudInitConfig) { c.Spec.Firewall.Rules = c.Spec.Firewall.Rules[:1] })
	mustReconcile(t, r, "fw")
	if fw.comments() != "pvekit: ping, by hand" {
		t.Errorf("rules = %s", fw.comments())
	}

	// The last look was at another VM that had this VMID.
	last := r.firewalls[int(vm.VMID)]
	last.vm = "another"
	r.firewalls[int(vm.VMID)], fw.options.Enable = last, &off
	mustReconcile(t, r, "fw")
	if *fw.options.Enable != 1 {
		t.Error("didn't look at a new VM with an old VMID")
	}

	// Without the field, the VM keeps what it has.
	changeFirewall(t, pve, "fw", func(c *v1alpha1.CloudInitConfig) { c.Spec.Firewall = nil })
	now = now.Add(firewallCheckEvery)
	before = len(pve.fwCalls)
	mustReconcile(t, r, "fw")
	if len(pve.fwCalls) != before {
		t.Error("asked about a firewall that isn't wanted")
	}
}

// VMs that were made without a firewall don't get one while they run.
func TestFirewallLater(t *testing.T) {
	pve := newFakeProxmox()
	r := firewallPool(t, pve, "fw-later", nil)
	for range 4 {
		mustReconcile(t, r, "fw-later")
	}
	vm := nodePoolNow(t, "fw-later").Status.VMs[0]
	if cfg := pve.vms[int(vm.VMID)].cfg; strings.Contains(cfg["net0"], "firewall") {
		t.Errorf("net0 = %q", cfg["net0"])
	}
	changeFirewall(t, pve, "fw-later", func(c *v1alpha1.CloudInitConfig) { c.Spec.Firewall = workersFirewall() })
	before := len(pve.fwCalls)
	mustReconcile(t, r, "fw-later")
	if len(pve.fwCalls) != before {
		t.Error("changed the firewall of a VM that has none")
	}
}

func TestFirewallHash(t *testing.T) {
	hash := func(f *v1alpha1.Firewall) string {
		np, cic := hashInput()
		cic.Spec.Firewall = f
		return configHash(bytes.Repeat([]byte{1}, hashKeySize), np, poolSize(np), cic)
	}
	if hash(workersFirewall()) != hash(&v1alpha1.Firewall{}) {
		t.Error("the rules reach running VMs, so they must not make them outdated")
	}
}

func TestFirewallConfig(t *testing.T) {
	on := proxmox.Int(1)
	for name, tt := range map[string]struct {
		change func(*fakeProxmox, *v1alpha1.Firewall)
		ready  bool
		want   string
	}{
		"on":  {func(f *fakeProxmox, _ *v1alpha1.Firewall) { f.firewalls[proxmox.ClusterFirewall].options.Enable = &on }, true, "storages are usable"},
		"off": {func(*fakeProxmox, *v1alpha1.Firewall) {}, true, "the firewall is off for the whole Proxmox cluster"},
		"denied": {func(f *fakeProxmox, _ *v1alpha1.Firewall) {
			f.firewallErr = map[string]error{"options": errors.New("403")}
		}, true, "storages are usable"},
		"bad": {func(_ *fakeProxmox, w *v1alpha1.Firewall) { w.Rules[0].Ports[0] = "0" }, false, `firewall.rules[0].ports: "0" isn't`},
	} {
		pve := newFakeProxmox()
		_, _ = pve.firewall("test", proxmox.ClusterFirewall)
		cic := validCloudInitConfig("fw-config-" + name)
		cic.Spec.Firewall = workersFirewall()
		tt.change(pve, cic.Spec.Firewall)
		create(t, cic)
		if err := reconcileOnce(t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}, cic.Name); err != nil {
			t.Fatal(err)
		}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(cic), cic); err != nil {
			t.Fatal(err)
		}
		c := condition(t, cic.Status.Conditions, v1alpha1.ConditionReady)
		if (c.Status == "True") != tt.ready || !strings.Contains(c.Message, tt.want) || name != "off" && strings.Contains(c.Message, "is off") {
			t.Errorf("%s: Ready = %+v", name, c)
		}
	}
	cic := validCloudInitConfig("fw-config-ports")
	cic.Spec.Firewall = &v1alpha1.Firewall{Rules: []v1alpha1.FirewallRule{{Ports: []string{"22"}}}}
	if err := k8sClient.Create(context.Background(), cic); err == nil {
		t.Error("accepted ports without a protocol")
		_ = k8sClient.Delete(context.Background(), cic)
	}
}

// The status is lost before a VM's firewall is set up. The VM is found again, and it still gets its
// firewall before it starts.
func TestFirewallOfFoundVM(t *testing.T) {
	const name = "firewall-found"
	pve := newFakeProxmox()
	pve.instantClone = true
	r := firewallPool(t, pve, name, workersFirewall())
	pve.firewallErr = map[string]error{"set": errors.New("not now"), "add": errors.New("not now")}
	for range 6 {
		_ = reconcileOnce(t, r, name)
	}
	np := getNodePool(t, name)
	if len(np.Status.VMs) != 1 || pve.count("Power") > 0 {
		t.Fatalf("VMs = %+v, want one that hasn't started", np.Status.VMs)
	}
	e := np.Status.VMs[0]
	np.Status.VMs = nil
	if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
	_ = reconcileOnce(t, r, name)
	if pve.count("Power") > 0 {
		t.Error("the VM started without its firewall")
	}
	pve.firewallErr = nil
	for range 4 {
		_ = reconcileOnce(t, r, name)
	}
	if fw := pve.firewallOf(e); pve.count("Power") == 0 || len(fw.rules) != 2 {
		t.Errorf("rules = %+v, want two, and the VM started", fw.rules)
	}
}
