package controller

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func pciDevices(mappings ...string) (ds []v1alpha1.PCIDevice) {
	for _, m := range mappings {
		ds = append(ds, v1alpha1.PCIDevice{Mapping: m})
	}
	return ds
}

func TestPCIParams(t *testing.T) {
	for name, tt := range map[string]struct {
		mappings []string
		cfg      proxmox.VMConfig
		want     map[string]string
	}{
		"none":            {nil, proxmox.VMConfig{"machine": "q35"}, map[string]string{}},
		"two":             {[]string{"gpu", "nic"}, proxmox.VMConfig{}, map[string]string{"hostpci0": "mapping=gpu", "hostpci1": "mapping=nic"}},
		"PCI Express":     {[]string{"gpu"}, proxmox.VMConfig{"machine": "pc-q35-9.2"}, map[string]string{"hostpci0": "mapping=gpu,pcie=1"}},
		"the template's":  {[]string{"gpu", "gpu"}, proxmox.VMConfig{"hostpci0": "mapping=x", "hostpci2": "mapping=x"}, map[string]string{"hostpci1": "mapping=gpu", "hostpci3": "mapping=gpu"}},
		"another machine": {[]string{"gpu"}, proxmox.VMConfig{"machine": "pc-i440fx-9.2"}, map[string]string{"hostpci0": "mapping=gpu"}},
	} {
		if got := pciParams(tt.mappings, tt.cfg); !maps.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", name, got, tt.want)
		}
	}
}

// releaseDevices lets go of a pool's devices after the test. All tests share the Kubernetes API,
// where the pool stays for a while.
func releaseDevices(t *testing.T, name string) {
	t.Cleanup(func() {
		var np v1alpha1.VMNodePool
		if k8sClient.Get(context.Background(), client.ObjectKey{Name: name}, &np) != nil {
			return
		}
		np.Status.VMs = nil
		if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
			t.Error(err)
		}
	})
}

func pciPool(t *testing.T, pve *fakeProxmox, name string, replicas int32, mappings ...string) *VMNodePoolReconciler {
	t.Helper()
	pve.instantClone = true
	cic := readyConfig(t, pve, name, nil)
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas, np.Spec.VM.PCIDevices = ptr(replicas), pciDevices(mappings...)
	create(t, np)
	releaseDevices(t, name)
	return newNodePoolReconciler(pve)
}

// Each Proxmox node has one device, so the fourth VM has none, also when a VM is powered off or
// belongs to another pool.
func TestPCIDevices(t *testing.T) {
	pve := newFakeProxmox()
	r := pciPool(t, pve, "pci", 2, "gpu")
	for range 8 {
		mustReconcile(t, r, "pci")
	}
	np := nodePoolNow(t, "pci")
	if len(np.Status.VMs) != 2 {
		t.Fatalf("VMs = %+v", np.Status.VMs)
	}
	for _, e := range np.Status.VMs {
		if cfg := pve.vms[int(e.VMID)].cfg; e.Phase != v1alpha1.VMPhaseReady || cfg["hostpci0"] != "mapping=gpu" || !slices.Equal(e.PCIDevices, []string{"gpu"}) {
			t.Errorf("VM %+v, config %v", e, cfg)
		}
	}
	other := validVMNodePool("pci-other", "pci")
	other.Spec.Replicas, other.Spec.VM.PCIDevices = ptr(int32(2)), pciDevices("gpu")
	create(t, other)
	releaseDevices(t, "pci-other")
	pve.vms[int(np.Status.VMs[0].VMID)].running = false
	for range 8 {
		mustReconcile(t, r, "pci-other")
	}
	got := nodePoolNow(t, "pci-other")
	on := []string{np.Status.VMs[0].Node, np.Status.VMs[1].Node}
	for _, e := range got.Status.VMs {
		on = append(on, e.Node)
	}
	slices.Sort(on)
	c := condition(t, got.Status.Conditions, "Ready")
	if !slices.Equal(on, []string{"pve1", "pve2", "pve3"}) || c.Status != "False" || strings.Count(c.Message, "1 of its 1 device(s) in the PCI resource mapping gpu are in use, 1 needed") != 3 {
		t.Errorf("VMs on %v, Ready = %+v", on, c)
	}
}

func TestPCIDevicesNoRoom(t *testing.T) {
	for name, tt := range map[string]struct {
		mappings []string
		want     string // why there is no VM, or the node it's on
	}{
		"unknown":    {[]string{"nic"}, "the PCI resource mapping nic doesn't exist, or the token has no grant on it"},
		"virtual":    {[]string{"vgpu"}, "the PCI resource mapping vgpu is for virtual devices (mdev), which the operator doesn't support"},
		"one-node":   {[]string{"tpu"}, "pve3"},
		"two-of-one": {[]string{"gpu", "gpu"}, "0 of its 1 device(s) in the PCI resource mapping gpu are in use, 2 needed"},
		"two":        {[]string{"tpu", "tpu"}, "pve3"},
		"both":       {[]string{"tpu", "gpu"}, "pve3"},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.mappings = append(pve.mappings, proxmox.PCIMapping{ID: "vgpu", Mdev: 1, Map: []string{"node=pve1,path=0000:02:00.0"}},
				proxmox.PCIMapping{ID: "tpu", Map: []string{"node=pve3,path=0000:02:00.0", "node=pve3,path=0000:03:00.0"}})
			r := pciPool(t, pve, "pci-"+name, 1, tt.mappings...)
			for range 6 {
				mustReconcile(t, r, "pci-"+name)
			}
			np := nodePoolNow(t, "pci-"+name)
			if strings.HasPrefix(tt.want, "pve") {
				if len(np.Status.VMs) != 1 || np.Status.VMs[0].Node != tt.want || np.Status.VMs[0].Phase != v1alpha1.VMPhaseReady {
					t.Errorf("VMs = %+v, want one on %s", np.Status.VMs, tt.want)
				}
				return
			}
			if c := condition(t, np.Status.Conditions, "Ready"); len(np.Status.VMs) != 0 || !strings.Contains(c.Message, tt.want) {
				t.Errorf("Ready = %+v, VMs = %+v", c, np.Status.VMs)
			}
		})
	}
}

// A VM that the token can't see has the device of the node that is tried first.
func TestPCIDeviceTaken(t *testing.T) {
	pve := newFakeProxmox()
	pve.vms[77] = &fakeVM{vmid: 77, node: "pve2", hidden: true, running: true, cfg: proxmox.VMConfig{"hostpci0": "mapping=gpu"}}
	r := pciPool(t, pve, "pci-taken", 1, "gpu")
	now := time.Now()
	r.Now = func() time.Time { return now }
	var tried []string
	var said string
	for range 20 {
		_ = reconcileOnce(t, r, "pci-taken")
		np := nodePoolNow(t, "pci-taken")
		said += condition(t, np.Status.Conditions, "Ready").Message + "\n"
		for _, e := range np.Status.VMs {
			if !slices.Contains(tried, e.Node) {
				tried = append(tried, e.Node)
			}
		}
		now = now.Add(20 * time.Second)
	}
	np := nodePoolNow(t, "pci-taken")
	if len(tried) != 2 || tried[0] != "pve2" || len(np.Status.VMs) != 1 || np.Status.VMs[0].Phase != v1alpha1.VMPhaseReady {
		t.Errorf("tried %v, VMs %+v", tried, np.Status.VMs)
	}
	if !strings.Contains(said, "already in use by VMID '77'") {
		t.Errorf("the condition said %s", said)
	}
}

// With a device to spare the new VM comes first, otherwise the old one goes first.
func TestReplaceOutdatedPCIDevices(t *testing.T) {
	for name, tt := range map[string]struct {
		vms          int32
		most, fewest int
	}{"spare": {2, 3, 2}, "none-spare": {3, 3, 2}} {
		t.Run(name, func(t *testing.T) {
			s := startReplacing(t, "pci-"+name, tt.vms, func(s *v1alpha1.VMNodePoolSpec) { s.VM.PCIDevices = pciDevices("gpu") })
			releaseDevices(t, s.name)
			s.change()
			s.until("replaced", s.finished)
			if s.most != tt.most || s.fewest != tt.fewest {
				t.Errorf("at most %d VMs, at least %d usable; want %d and %d", s.most, s.fewest, tt.most, tt.fewest)
			}
		})
	}
}

// No VM goes when the new one couldn't have its device either.
func TestReplaceOutdatedPCIDevicesTypo(t *testing.T) {
	s := startReplacing(t, "pci-typo", 3, func(s *v1alpha1.VMNodePoolSpec) { s.VM.PCIDevices = pciDevices("gpu") })
	releaseDevices(t, s.name)
	np := getNodePool(t, s.name)
	np.Spec.VM.PCIDevices = pciDevices("gpus")
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
	s.passes(20)
	if s.left() != 3 || s.fewest != 3 || !strings.Contains(s.says(), "the PCI resource mapping gpus doesn't exist") {
		t.Errorf("%d of 3 VMs left, at least %d usable; %s", s.left(), s.fewest, s.says())
	}
}

// A VM that has been up keeps its disks, however long it has to wait for its device.
func TestPCIDeviceTakenLater(t *testing.T) {
	pve := newFakeProxmox()
	r := pciPool(t, pve, "pci-later", 1, "gpu")
	for range 6 {
		mustReconcile(t, r, "pci-later")
	}
	vm := nodePoolNow(t, "pci-later").Status.VMs[0]
	pve.vms[int(vm.VMID)].running = false
	pve.vms[77] = &fakeVM{vmid: 77, node: vm.Node, hidden: true, running: true, cfg: proxmox.VMConfig{"hostpci0": "mapping=gpu"}}
	for range 6 {
		_ = reconcileOnce(t, r, "pci-later")
	}
	vms := nodePoolNow(t, "pci-later").Status.VMs
	if len(vms) != 1 || vms[0].Name != vm.Name || !strings.Contains(vms[0].Message, "already in use") {
		t.Fatalf("VMs = %+v", vms)
	}
	delete(pve.vms, 77)
	for range 4 {
		_ = reconcileOnce(t, r, "pci-later")
	}
	if vms = nodePoolNow(t, "pci-later").Status.VMs; vms[0].Name != vm.Name || vms[0].Phase != v1alpha1.VMPhaseReady {
		t.Errorf("VMs = %+v", vms)
	}
}

func TestMappingsIn(t *testing.T) {
	cfg := proxmox.VMConfig{"hostpci0": "mapping=gpu,pcie=1", "hostpci3": "0000:01:00.0", "hostpci15": "x-vga=1,mapping=nic"}
	if got := mappingsIn(cfg); !slices.Equal(got, []string{"gpu", "nic"}) {
		t.Errorf("mappings = %v", got)
	}
}

// A VM that the status doesn't have any more still has its device.
func TestPCIDeviceAdopted(t *testing.T) {
	pve := newFakeProxmox()
	r := pciPool(t, pve, "pci-adopted", 1, "gpu")
	for range 6 {
		mustReconcile(t, r, "pci-adopted")
	}
	np := nodePoolNow(t, "pci-adopted")
	np.Status.VMs = nil
	if err := k8sClient.Status().Update(context.Background(), np); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, r, "pci-adopted")
	if vms := nodePoolNow(t, "pci-adopted").Status.VMs; len(vms) != 1 || !slices.Equal(vms[0].PCIDevices, []string{"gpu"}) {
		t.Errorf("VMs = %+v", vms)
	}
}

// Two VMs that are created at once don't get the same device.
func TestPCIDevicesAtOnce(t *testing.T) {
	pve := newFakeProxmox()
	pve.mappings[0].Map = pve.mappings[0].Map[:1]
	r := pciPool(t, pve, "pci-once", 2, "gpu")
	r.MaxNewVMs = 5
	for range 6 {
		_ = reconcileOnce(t, r, "pci-once")
		if vms := nodePoolNow(t, "pci-once").Status.VMs; len(vms) > 1 {
			t.Fatalf("VMs = %+v, want one", vms)
		}
	}
}

// Without another node, a VM waits for its device, and isn't cloned again and again.
func TestPCIDeviceTakenEverywhere(t *testing.T) {
	pve := newFakeProxmox()
	pve.mappings[0].Map = pve.mappings[0].Map[1:2]
	pve.vms[77] = &fakeVM{vmid: 77, node: "pve2", hidden: true, running: true, cfg: proxmox.VMConfig{"hostpci0": "mapping=gpu"}}
	r := pciPool(t, pve, "pci-wait", 1, "gpu")
	now := time.Now()
	r.Now = func() time.Time { return now }
	names := map[string]bool{}
	pass := func(n int) (e v1alpha1.VMStatus) {
		for range n {
			_ = reconcileOnce(t, r, "pci-wait")
			for _, e = range nodePoolNow(t, "pci-wait").Status.VMs {
				names[e.Name] = true
			}
			now = now.Add(20 * time.Second)
		}
		return e
	}
	if e := pass(15); e.Phase != v1alpha1.VMPhaseFailed || !strings.Contains(e.Message, "already in use") || len(names) != 1 {
		t.Fatalf("VM %+v, names %v", e, names)
	}
	delete(pve.vms, 77)
	if e := pass(4); e.Phase != v1alpha1.VMPhaseReady || len(names) != 1 {
		t.Errorf("VM %+v, names %v", e, names)
	}
}

// With all devices taken by others, a VM is tried on each node once, and then waits.
func TestPCIDeviceTakenOnTwoNodes(t *testing.T) {
	pve := newFakeProxmox()
	pve.mappings[0].Map = pve.mappings[0].Map[:2]
	for vmid, node := range map[int]string{77: "pve1", 78: "pve2"} {
		pve.vms[vmid] = &fakeVM{vmid: vmid, node: node, hidden: true, running: true, cfg: proxmox.VMConfig{"hostpci0": "mapping=gpu"}}
	}
	r := pciPool(t, pve, "pci-both-taken", 1, "gpu")
	now := time.Now()
	r.Now = func() time.Time { return now }
	names := map[string]bool{}
	for range 24 { // 8 minutes
		_ = reconcileOnce(t, r, "pci-both-taken")
		for _, e := range nodePoolNow(t, "pci-both-taken").Status.VMs {
			names[e.Name] = true
		}
		now = now.Add(20 * time.Second)
	}
	if len(names) != 2 {
		t.Errorf("VMs %v, want one per node", names)
	}
}

// Another problem than the start isn't one of the device.
func TestPCIDeviceRefused(t *testing.T) {
	pve := newFakeProxmox()
	r := pciPool(t, pve, "pci-refused", 1, "gpu")
	pve.before = func(call string) {
		pve.err = nil
		if strings.Contains(call, "hostpci") {
			pve.err = errors.New("Permission check failed (/mapping/pci/gpu, Mapping.Use)")
		}
	}
	names := map[string]bool{}
	for range 8 {
		_ = reconcileOnce(t, r, "pci-refused")
		for _, e := range nodePoolNow(t, "pci-refused").Status.VMs {
			names[e.Name] = true
		}
	}
	if e := nodePoolNow(t, "pci-refused").Status.VMs; len(names) != 1 || e[0].Phase != v1alpha1.VMPhaseFailed || !strings.Contains(e[0].Message, "Mapping.Use") {
		t.Errorf("VMs %+v, names %v", e, names)
	}
}
