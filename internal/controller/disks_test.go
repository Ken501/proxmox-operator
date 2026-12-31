package controller

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func extraDisk(name, storage string) v1alpha1.ExtraDisk {
	return v1alpha1.ExtraDisk{Name: name, Size: resource.MustParse("200Gi"), Storage: storage}
}

func TestMissingDisks(t *testing.T) {
	data, logs := extraDisk("data", ""), extraDisk("logs", "slow")
	logs.SSD, logs.Discard = true, ptr(false)
	want := []v1alpha1.ExtraDisk{data, logs}
	for name, tt := range map[string]struct {
		cfg  proxmox.VMConfig
		want url.Values
	}{
		"new": {proxmox.VMConfig{"scsi0": "fast:vm-1-disk-0,size=32G"},
			url.Values{"scsi1": {"fast:200,serial=data,discard=on"}, "scsi2": {"slow:200,serial=logs,ssd=1"}}},
		"no scsi disk": {proxmox.VMConfig{"virtio0": "fast:vm-1-disk-0,size=32G", "scsihw": "virtio-scsi-pci"},
			url.Values{"scsi0": {"fast:200,serial=data,discard=on"}, "scsi1": {"slow:200,serial=logs,ssd=1"}}},
		"a gap": {proxmox.VMConfig{"scsi0": "a", "scsi2": "b"},
			url.Values{"scsi1": {"fast:200,serial=data,discard=on"}, "scsi3": {"slow:200,serial=logs,ssd=1"}}},
		"one there": {proxmox.VMConfig{"scsi0": "a", "scsi1": "fast:vm-1-disk-1,discard=on,serial=data,size=200G"},
			url.Values{"scsi2": {"slow:200,serial=logs,ssd=1"}}},
		"a longer name": {proxmox.VMConfig{"scsi1": "slow:vm-1-disk-1,serial=logs,size=200G", "scsi2": "fast:vm-1-disk-1,serial=data2,size=200G"},
			url.Values{"scsi0": {"fast:200,serial=data,discard=on"}}},
		"all there": {proxmox.VMConfig{"scsi0": "x:y,serial=logs", "scsi1": "x:z,serial=data"}, url.Values{}},
	} {
		if got := missingDisks(want, tt.cfg, "fast"); got.Encode() != tt.want.Encode() {
			t.Errorf("%s: %v, want %v", name, got, tt.want)
		}
	}
}

func disksPool(t *testing.T, pve *fakeProxmox, name string, disks ...v1alpha1.ExtraDisk) *VMNodePoolReconciler {
	t.Helper()
	pve.instantClone = true
	cic := readyConfig(t, pve, name, nil)
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas, np.Spec.VM.ExtraDisks = ptr(int32(1)), disks
	create(t, np)
	return newNodePoolReconciler(pve)
}

func TestExtraDisks(t *testing.T) {
	pve := newFakeProxmox()
	pve.storages = append(pve.storages, proxmox.Storage{Storage: "slow", Type: "dir", Content: "images"})
	r := disksPool(t, pve, "disks", extraDisk("data", ""), extraDisk("logs", "slow"))
	// Proxmox is busy, but adds the disks: they must not be added twice.
	once := true
	pve.before = func(call string) {
		pve.updateErr = nil
		if strings.Contains(call, "serial") {
			for _, vm := range pve.vms {
				if vm.running {
					t.Error("the VM started before it had its disks")
				}
			}
		}
		if once && strings.Contains(call, "serial") {
			once, pve.updateErr = false, &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		}
	}
	for range 6 {
		_ = reconcileOnce(t, r, "disks")
	}
	vm := nodePoolNow(t, "disks").Status.VMs[0]
	cfg := pve.vms[int(vm.VMID)].cfg
	if vm.Phase != v1alpha1.VMPhaseReady || once || pve.disks != 2 ||
		!strings.HasPrefix(cfg["scsi1"], "local-lvm:") || !strings.Contains(cfg["scsi1"], "serial=data") ||
		!strings.HasPrefix(cfg["scsi2"], "slow:") || !strings.Contains(cfg["scsi2"], "serial=logs") {
		t.Fatalf("VM %+v, %d disks, config %v", vm, pve.disks, cfg)
	}
	named := false
	for _, iso := range pve.isos {
		named = named || strings.Contains(string(iso), "pvekit-data") && strings.Contains(string(iso), "pvekit-logs")
	}
	if !named {
		t.Error("the VM doesn't name its disks")
	}
	// A disk that is added later is for new VMs, also when this one was only powered off.
	np := nodePoolNow(t, "disks")
	np.Spec.VM.ExtraDisks = append(np.Spec.VM.ExtraDisks, extraDisk("more", ""))
	if err := k8sClient.Update(context.Background(), np); err != nil {
		t.Fatal(err)
	}
	pve.vms[int(vm.VMID)].running = false
	for range 4 {
		mustReconcile(t, r, "disks")
	}
	if pve.disks != 2 || !pve.vms[int(vm.VMID)].running {
		t.Errorf("%d disks, running %v; want no new disk", pve.disks, pve.vms[int(vm.VMID)].running)
	}
}

func TestExtraDisksRefused(t *testing.T) {
	pve := newFakeProxmox()
	r := disksPool(t, pve, "disks-refused", extraDisk("data", ""))
	pve.before = func(call string) {
		pve.updateErr = nil
		if strings.Contains(call, "serial") {
			pve.updateErr = errors.New("not enough space")
		}
	}
	var all string
	for range 3 {
		_ = reconcileOnce(t, r, "disks-refused")
		for _, e := range nodePoolNow(t, "disks-refused").Status.VMs {
			all += e.Message + "\n"
		}
	}
	if !strings.Contains(all, "adding the extra disks: not enough space") {
		t.Errorf("messages = %q", all)
	}
}

func TestExtraDiskStorages(t *testing.T) {
	for name, tt := range map[string]struct {
		storage *proxmox.Storage
		want    string // why there is no VM, or the node it's on
	}{
		"missing": {nil, "the storage extra of the extra disk data doesn't exist, or the token has no grant on it"},
		"content": {&proxmox.Storage{Storage: "extra", Content: "iso"}, "the storage extra of the extra disk data doesn't allow the content type images"},
		"node":    {&proxmox.Storage{Storage: "extra", Content: "images", Nodes: "pve3"}, "pve3"},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			if tt.storage != nil {
				pve.storages = append(pve.storages, *tt.storage)
			}
			for i := range pve.nodes {
				pve.vms[9000+i] = pve.template(9000+i, pve.nodes[i].Node)
			}
			r := disksPool(t, pve, "disks-"+name, extraDisk("data", "extra"))
			for range 3 {
				mustReconcile(t, r, "disks-"+name)
			}
			np := nodePoolNow(t, "disks-"+name)
			if name == "node" {
				if len(np.Status.VMs) != 1 || np.Status.VMs[0].Node != tt.want {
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

func TestExtraDiskSpecs(t *testing.T) {
	for name, d := range map[string]v1alpha1.ExtraDisk{
		"long name": extraDisk(strings.Repeat("a", 21), ""), "comma": extraDisk("a,b", ""), "upper case": extraDisk("Data", ""),
	} {
		np := validVMNodePool("disks-bad", "x")
		np.Spec.VM.ExtraDisks = []v1alpha1.ExtraDisk{d}
		if err := k8sClient.Create(context.Background(), np); err == nil {
			t.Errorf("%s: accepted", name)
			_ = k8sClient.Delete(context.Background(), np)
		}
	}
	np := validVMNodePool("disks-bad", "x")
	np.Spec.VM.ExtraDisks = []v1alpha1.ExtraDisk{extraDisk("a", ""), extraDisk("a", "")}
	if err := k8sClient.Create(context.Background(), np); err == nil {
		t.Error("accepted the same name twice")
		_ = k8sClient.Delete(context.Background(), np)
	}
	for size, ok := range map[string]bool{"1Gi": true, "1024Mi": true, "1500Mi": false, "0": false, "-1Gi": false, "10G": false} {
		vm := validVMNodePool("x", "x").Spec.VM
		vm.ExtraDisks = []v1alpha1.ExtraDisk{{Name: "a", Size: resource.MustParse(size)}}
		if msg := validateVMSpec(vm); (msg == "") != ok {
			t.Errorf("%s: %q", size, msg)
		}
	}
}

func TestExtraDisksHash(t *testing.T) {
	hash := func(disks ...v1alpha1.ExtraDisk) string {
		np, cic := hashInput()
		np.Spec.VM.ExtraDisks = disks
		return configHash(bytes.Repeat([]byte{1}, hashKeySize), np, poolSize(np), cic)
	}
	_, cic := hashInput()
	a, b := extraDisk("a", ""), extraDisk("b", "x")
	base := hash(a, b)
	mib, explicit, bigger, ssd, keep := a, a, a, a, a
	mib.Size, explicit.Storage, explicit.Discard = resource.MustParse("204800Mi"), cic.Spec.Storage, ptr(true)
	if hash(b, a) != base || hash(mib, b) != base || hash(explicit, b) != base {
		t.Error("the same disks, written otherwise, give another hash")
	}
	bigger.Size, ssd.SSD, keep.Discard = resource.MustParse("201Gi"), true, ptr(false)
	for name, other := range map[string]v1alpha1.ExtraDisk{"size": bigger, "ssd": ssd, "discard": keep, "storage": extraDisk("a", "y")} {
		if hash(other, b) == base {
			t.Errorf("%s: the same hash", name)
		}
	}
}
