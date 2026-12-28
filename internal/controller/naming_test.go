package controller

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// namedPool creates a pool whose VMs are named after their addresses. The returned function
// reconciles it n times, each time as if by a replica that has just taken over.
func namedPool(t *testing.T, pve *fakeProxmox, name string, replicas int32) (*v1alpha1.CloudInitConfig, func(n int) v1alpha1.VMNodePool) {
	t.Helper()
	forgetVMs(t)
	pve.instantClone = true
	cic := readyConfig(t, pve, name+"-config", nil)
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas, np.Spec.VMNameTemplate = ptr(replicas), "{ip}-worker-{random}"
	create(t, np)
	return cic, func(n int) v1alpha1.VMNodePool {
		t.Helper()
		for range n {
			mustReconcile(t, newNodePoolReconciler(pve), name)
		}
		return getNodePool(t, name)
	}
}

func setReplicas(t *testing.T, name string, replicas int32) {
	t.Helper()
	np := getNodePool(t, name)
	np.Spec.Replicas = ptr(replicas)
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
}

func loseStatus(t *testing.T, name string) {
	t.Helper()
	np := getNodePool(t, name)
	np.Status.VMs = nil
	if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
}

// checkNamed checks that all VMs are Ready and named after their addresses everywhere.
func checkNamed(t *testing.T, pve *fakeProxmox, np v1alpha1.VMNodePool, want int) {
	t.Helper()
	expectReady(t, np, metav1.ConditionTrue, v1alpha1.ReasonReady)
	if len(np.Status.VMs) != want {
		t.Fatalf("%d VMs, want %d: %+v", len(np.Status.VMs), want, np.Status.VMs)
	}
	for _, e := range np.Status.VMs {
		ip := strings.ReplaceAll(e.Addresses[0], ".", "-")
		if !regexp.MustCompile("^" + ip + "-worker-[" + suffixChars + "]{5}$").MatchString(e.Name) {
			t.Errorf("name = %s, want %s-worker-xxxxx", e.Name, ip)
		}
		if first := "vm" + strings.TrimPrefix(e.Name, ip); !strings.HasPrefix(e.InitialName, "vm") || !strings.HasSuffix(e.InitialName, first[2:]) {
			t.Errorf("initialName = %s of %s", e.InitialName, e.Name)
		}
		if name := pve.vms[int(e.VMID)].cfg["name"]; name != e.Name {
			t.Errorf("VM %d is called %s in Proxmox, and %s in the status", e.VMID, name, e.Name)
		}
	}
}

func TestNameByAddress(t *testing.T) {
	pve := newFakeProxmox()
	cic, pass := namedPool(t, pve, "ip-names", 3)
	got := pass(12)
	checkNamed(t, pve, got, 3)
	for _, e := range got.Status.VMs {
		if _, ok := pve.isos[e.Node+"/"+isoVolume(cic.Spec.ISOStorage, e.InitialName)]; !ok {
			t.Errorf("no ISO of %s", e.InitialName)
		}
		// cloud-init knows the VM by its first name, also in what it leaves for the host keys.
		if !slices.Equal(e.HostKeys, []string{testHostKey(int(e.VMID))}) {
			t.Errorf("host keys of %s = %q (%s)", e.Name, e.HostKeys, e.HostKeysMessage)
		}
	}

	// VMs that are found again keep both names.
	loseStatus(t, got.Name)
	again := pass(4)
	checkNamed(t, pve, again, 3)
	for i, e := range again.Status.VMs {
		if was := got.Status.VMs[i]; e.Name != was.Name || e.InitialName != was.InitialName {
			t.Errorf("names = %s, %s; want %s, %s", e.Name, e.InitialName, was.Name, was.InitialName)
		}
	}

	// Another address later doesn't change the name.
	pve.guestIPs = []string{"192.0.2.99"}
	for i, e := range pass(4).Status.VMs {
		if e.Name != got.Status.VMs[i].Name || e.Addresses[0] != "192.0.2.99" {
			t.Errorf("after another address: %s with %v, want %s", e.Name, e.Addresses, got.Status.VMs[i].Name)
		}
	}
	pve.guestIPs = nil

	setReplicas(t, got.Name, 0)
	if np := pass(12); len(np.Status.VMs) != 0 {
		t.Fatalf("VMs left: %+v", np.Status.VMs)
	}
	if len(pve.isos) != 0 {
		t.Errorf("%d ISOs left", len(pve.isos))
	}
}

// The status is lost, or the operator stops, at every step on the way to the name.
func TestNameByAddressInterrupted(t *testing.T) {
	for lost := range 9 {
		pve := newFakeProxmox()
		name := "ip-lost-" + string(rune('a'+lost))
		_, pass := namedPool(t, pve, name, 1)
		pass(lost + 1)
		if len(pve.vms) > 3 { // the clone exists
			loseStatus(t, name)
		}
		checkNamed(t, pve, pass(10), 1)
		if n := pve.clones(); n != 1 {
			t.Errorf("status lost after pass %d: %d VMs cloned", lost+1, n)
		}
		setReplicas(t, name, 0)
		if np := pass(10); len(np.Status.VMs) != 0 || len(pve.isos) != 0 {
			t.Errorf("status lost after pass %d: %d VMs and %d ISOs left", lost+1, len(np.Status.VMs), len(pve.isos))
		}
	}

	// Proxmox has renamed the VM, and the operator didn't get the answer.
	pve := newFakeProxmox()
	_, pass := namedPool(t, pve, "ip-answer", 1)
	renamed := false
	pve.hostName = func(_ int, name string) (string, error) {
		if !renamed {
			renamed, pve.updateErr = true, errors.New("timeout")
		}
		return name, nil
	}
	for range 12 {
		np := pass(1)
		if renamed && pve.updateErr != nil {
			if e := np.Status.VMs[0]; e.Phase == v1alpha1.VMPhaseReady {
				t.Error("Ready before the name was confirmed")
			}
			pve.updateErr = nil
		}
	}
	checkNamed(t, pve, getNodePool(t, "ip-answer"), 1)
}

// A HostConfig run checks that a host is the VM it should be by its cloud-init instance ID, which
// is the name that the VM was created with.
func TestNameByAddressInstanceID(t *testing.T) {
	pve := newFakeProxmox()
	_, pass := namedPool(t, pve, "ip-instance", 1)
	e := pass(10).Status.VMs[0]
	hc := &v1alpha1.HostConfig{Spec: v1alpha1.HostConfigSpec{VMNodePoolRef: &v1alpha1.VMNodePoolReference{Name: "ip-instance"}}}
	r := &HostConfigReconciler{Client: k8sClient}
	in := &inputs{down: map[string]bool{}, keyless: map[string]bool{}}
	if err := r.poolHosts(context.Background(), hc, in); err != nil {
		t.Fatal(err)
	}
	if len(in.hosts) != 1 || in.hosts[0].Name != e.Name || in.hosts[0].InstanceID != e.InitialName {
		t.Errorf("hosts = %+v, want %s with the instance ID %s", in.hosts, e.Name, e.InitialName)
	}
	if len(in.hosts) != 1 || len(in.hosts[0].HostKeys) != 1 || in.down[e.Name] {
		t.Errorf("hosts = %+v, down %v (%s); want one with its SSH host key", in.hosts, in.down, e.HostKeysMessage)
	}
}

// What a guest says about its name is never used, only compared.
func TestNameByAddressNotTrusted(t *testing.T) {
	for name, tt := range map[string]struct {
		host    func(int, string) (string, error)
		message string
	}{
		"other":  {func(int, string) (string, error) { return "control-plane-1", nil }, `change its host name from "control-plane-1"`},
		"suffix": {func(_ int, name string) (string, error) { return name + "x", nil }, "change its host name"},
		"empty":  {func(int, string) (string, error) { return "", nil }, `change its host name from ""`},
		"long":   {func(int, string) (string, error) { return strings.Repeat("a\n", 5000), nil }, "change its host name"},
		"silent": {func(int, string) (string, error) { return "", errors.New("no answer") }, "to report the host name: no answer"},
	} {
		pve := newFakeProxmox()
		pve.hostName = tt.host
		_, pass := namedPool(t, pve, "ip-guest-"+name, 1)
		np := pass(10)
		e := np.Status.VMs[0]
		if e.Phase != v1alpha1.VMPhaseStarting || !strings.HasPrefix(e.Name, "vm") || e.InitialName != "" || len(e.Message) > 500 || !strings.Contains(e.Message, tt.message) {
			t.Errorf("%s: %+v, want it Starting with %q", name, e, tt.message)
		}
		if got := pve.vms[int(e.VMID)].cfg["name"]; got != e.Name {
			t.Errorf("%s: renamed to %s", name, got)
		}
		// It goes on as soon as the name is right, also with a domain.
		pve.hostName = func(_ int, name string) (string, error) { return name + ".example.com", nil }
		checkNamed(t, pve, pass(3), 1)
	}
}

func TestNameByAddressTaken(t *testing.T) {
	pve := newFakeProxmox()
	blocked := true
	pve.hostName = func(_ int, name string) (string, error) {
		if blocked && pve.vms[700] == nil {
			pve.vms[700] = &fakeVM{vmid: 700, node: "pve1", pool: "other", cfg: proxmox.VMConfig{"name": name}}
			return "", errors.New("not yet")
		}
		return name, nil
	}
	_, pass := namedPool(t, pve, "ip-taken", 1)
	if e := pass(10).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseStarting || !strings.Contains(e.Message, "another VM is already called") {
		t.Errorf("VM = %+v", e)
	}
	blocked = false
	delete(pve.vms, 700)
	checkNamed(t, pve, pass(3), 1)
}

// A description that someone edited doesn't get into the first-boot script.
func TestNamePattern(t *testing.T) {
	for pattern, want := range map[string]bool{
		"{ip}-worker-7xk2p": true, "{ip}": true, "": false, "worker": false, `{ip}"; reboot; "`: false, "{ip}-$(id)": false, "{ip}-{pool}": false, "{ip}-": false,
	} {
		cfg := proxmox.VMConfig{"description": description("c", "np", nil) + patternLine(pattern)}
		if got := namePattern(cfg); (got == pattern && got != "") != want {
			t.Errorf("%q: %q", pattern, got)
		}
	}
	for drive, want := range map[string]string{
		"local:iso/pvekit-vm112-a.iso,media=cdrom": "vm112-a", "local:vm-112-cloudinit,media=cdrom": "", "": "", "none,media=cdrom": "", "local:iso/debian.iso": "",
	} {
		if got := nameFromISO(drive); got != want {
			t.Errorf("%q: %q, want %q", drive, got, want)
		}
	}
}
