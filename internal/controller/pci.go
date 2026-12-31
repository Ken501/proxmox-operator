package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// PCI devices of a Proxmox node that VMs get.

// maxHostPCI is how many PCI devices a VM can have in Proxmox.
const maxHostPCI = 16

// mappingsOf returns the PCI resource mappings that a new VM of the pool gets a device of, one
// entry per device.
func mappingsOf(np *v1alpha1.VMNodePool) []string {
	var names []string
	for _, d := range np.Spec.VM.PCIDevices {
		names = append(names, d.Mapping)
	}
	return names
}

// mappingsIn returns the PCI resource mappings that a VM has a device of, from its configuration.
func mappingsIn(cfg proxmox.VMConfig) []string {
	var names []string
	for i := range maxHostPCI {
		for part := range strings.SplitSeq(cfg[fmt.Sprintf("hostpci%d", i)], ",") {
			if name, ok := strings.CutPrefix(part, "mapping="); ok {
				names = append(names, name)
			}
		}
	}
	return names
}

// pciParams passes one device of each mapping to a VM. The template can have some of its own.
func pciParams(mappings []string, cfg proxmox.VMConfig) map[string]string {
	params := map[string]string{}
	at := 0
	for _, name := range mappings {
		for cfg[fmt.Sprintf("hostpci%d", at)] != "" {
			at++
		}
		value := "mapping=" + name
		if strings.Contains(cfg["machine"], "q35") { // the other machine type has no PCI Express
			value += ",pcie=1"
		}
		params[fmt.Sprintf("hostpci%d", at)] = value
		at++
	}
	return params
}

// noDevice returns why a Proxmox node has no PCI devices for another VM of the pool, "" when it
// has. It only knows of the operator's own VMs. When another VM uses a device, Proxmox refuses
// to start the new one, see startsElsewhere. The devices of the VM
// without count as free.
func (p *pass) noDevice(node string, s surroundings, without *v1alpha1.VMStatus) string {
	want := map[string]int{}
	for _, name := range mappingsOf(p.nodePool) {
		want[name]++
	}
	for _, name := range mappingsOf(p.nodePool) { // in the order of the spec
		at := slices.IndexFunc(s.mappings, func(m proxmox.PCIMapping) bool { return m.ID == name })
		if at < 0 {
			return fmt.Sprintf("the PCI resource mapping %s doesn't exist, or the token has no grant on it", name)
		}
		m := s.mappings[at]
		if m.Mdev == 1 {
			return fmt.Sprintf("the PCI resource mapping %s is for virtual devices (mdev), which the operator doesn't support", name)
		}
		has, used := m.DevicesOn(node), p.devicesUsed(node, name, s, without)
		switch {
		case has == 0:
			return "it has no device in the PCI resource mapping " + name
		case has-used < want[name]:
			return fmt.Sprintf("%d of its %d device(s) in the PCI resource mapping %s are in use, %d needed", used, has, name, want[name])
		}
	}
	return ""
}

// devicesUsed returns how many devices of a mapping the operator's VMs on a Proxmox node have,
// whether they run or not.
func (p *pass) devicesUsed(node, mapping string, s surroundings, without *v1alpha1.VMStatus) int {
	n := 0
	for _, np := range append([]v1alpha1.VMNodePool{*p.nodePool}, s.pools...) {
		for _, e := range np.Status.VMs {
			if e.Node != node || without != nil && e.VMID == without.VMID {
				continue
			}
			for _, name := range e.PCIDevices {
				if name == mapping {
					n++
				}
			}
		}
	}
	return n
}

// startsElsewhere is true when a VM with PCI devices that can't start should be created again on
// another Proxmox node: another VM may have its device, maybe for good. It has never been up, so
// nothing is lost. When no other node can take it, it stays, and the operator goes on trying.
func (p *pass) startsElsewhere(ctx context.Context, e *v1alpha1.VMStatus, step string) bool {
	if step != startStep || len(e.PCIDevices) == 0 || len(e.Addresses) > 0 {
		return false
	}
	around, err := p.lookAround(ctx)
	if err != nil {
		return false // a later pass asks again
	}
	nodes, err := p.withRoom(around, sizeOf(p.nodePool, e))
	failed := p.recentlyFailed()
	return err == nil && slices.ContainsFunc(nodes, func(n proxmox.Resource) bool {
		_, before := failed[n.Node]
		return n.Node != e.Node && !before
	})
}

// holding returns the VMs that must go before a new one can be created, because the new one gets
// their devices. There are none when others are free, or when it can't have theirs either.
func (p *pass) holding(ctx context.Context, may []old) ([]old, error) {
	if len(p.nodePool.Spec.VM.PCIDevices) == 0 {
		return nil, nil
	}
	around, err := p.lookAround(ctx)
	if err != nil {
		return nil, err
	}
	usable := func(node string) bool {
		where := p.nodePool.Spec.Placement.Nodes
		return online(p.nodes, node) && (len(where) == 0 || slices.Contains(where, node)) && !inMaintenance(p.nodePool, node)
	}
	for _, node := range p.nodes {
		if usable(node.Node) && p.noDevice(node.Node, around, nil) == "" {
			return nil, nil
		}
	}
	return slices.DeleteFunc(slices.Clone(may), func(o old) bool {
		return !usable(o.vm.Node) || p.noDevice(o.vm.Node, around, o.vm) != ""
	}), nil
}
