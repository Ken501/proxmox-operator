package controller

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// namePattern returns the name a VM gets at its first boot, with {ip} for its address, or "".
func namePattern(cfg proxmox.VMConfig) string {
	pattern := descriptionValues(cfg["description"])[descNamePattern]
	// People can edit a description in Proxmox, and the pattern becomes part of a script.
	if !strings.Contains(pattern, ipPlaceholder) || len(validation.IsDNS1123Label(withIP(pattern, "192.0.2.1"))) > 0 {
		return ""
	}
	return pattern
}

// patternLine is the line of a VM's description with its pattern.
func patternLine(pattern string) string {
	if pattern == "" {
		return ""
	}
	return descNamePattern + ": " + pattern + "\n"
}

// takeName gives a VM whose name contains its address that name, in Proxmox and then in the status.
// The VM has set it as its host name at its first boot. It returns what the VM still waits for, or
// "". This happens once, before the VM is Ready and so before it joins Kubernetes, where a node
// can't be renamed.
func (p *pass) takeName(ctx context.Context, e *v1alpha1.VMStatus, node string, vmid int, cfg proxmox.VMConfig, addrs []string) string {
	pattern := namePattern(cfg)
	if pattern == "" || e.InitialName != "" || e.Phase == v1alpha1.VMPhaseReady {
		return ""
	}
	host, err := p.Proxmox.GuestHostName(ctx, node, vmid)
	if err != nil {
		return fmt.Sprintf("waiting for the QEMU guest agent to report the host name: %v", err)
	}
	host, _, _ = strings.Cut(host, ".")
	// The guest decides what its agent answers, so the name is made here and only compared.
	name := ""
	for _, addr := range addrs {
		if n := withIP(pattern, addr); n == host {
			name = n
			break
		}
	}
	switch {
	case name == "":
		return fmt.Sprintf("waiting for the VM to change its host name from %.63q to %s", host, withIP(pattern, addrs[0]))
	case len(validation.IsDNS1123Label(name)) > 0:
		return fmt.Sprintf("the name %s isn't a host name", name)
	case name == e.Name:
		return "" // the status was lost after the VM got its name
	}
	if cfg["name"] != name { // otherwise the operator stopped right after this
		if p.seenNames[name] {
			return fmt.Sprintf("another VM is already called %s", name)
		}
		upid, err := p.Proxmox.UpdateVMConfig(ctx, node, vmid, url.Values{"name": {name}})
		if err == nil {
			err = p.Proxmox.WaitTask(ctx, upid, shortTask)
		}
		if err != nil {
			return fmt.Sprintf("renaming the VM to %s: %v", name, err)
		}
	}
	p.seenNames[name] = true
	p.event(ctx, e, normal, "Renamed", "VM %s (VMID %d) is now called %s", e.Name, vmid, name)
	e.InitialName, e.Name = e.Name, name
	return ""
}
