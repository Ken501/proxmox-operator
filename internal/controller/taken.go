package controller

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// New VMs that get an address the cluster already uses, because the DHCP range contains it. They
// would disturb whatever has it, so they are powered off before anything configures them.

// takenRetry is how long after its start such a VM is replaced. The lease of the old one, which
// isn't given back, then keeps the DHCP server from offering the address to the new one. It also
// keeps a DHCP range that is wrong altogether from causing one VM after another.
const takenRetry = 10 * time.Minute

// takenBy returns the first of a VM's addresses that the cluster already uses, and what has it.
// Only what the cluster's own components report counts: anybody who may create a Service could
// otherwise keep VMs from starting with spec.externalIPs.
func (p *pass) takenBy(ctx context.Context, vm string, addrs []string) (address, by string, err error) {
	mine := map[netip.Addr]string{}
	for _, a := range addrs {
		if ip, err := netip.ParseAddr(a); err == nil {
			mine[ip.Unmap()] = a
		}
	}
	has := func(text string) bool {
		ip, err := netip.ParseAddr(text)
		if err != nil {
			return false
		}
		address = mine[ip.Unmap()]
		return address != ""
	}
	var nodes corev1.NodeList
	if err := p.Reader.List(ctx, &nodes); err != nil {
		return "", "", fmt.Errorf("listing nodes: %w", err)
	}
	if slices.ContainsFunc(nodes.Items, func(n corev1.Node) bool { return n.Name == vm }) {
		return "", "", nil // it was in use before, and only missing in the status
	}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if !isNodeReady(n) { // the address of a node that is gone may be free again
			continue
		}
		for _, a := range n.Status.Addresses {
			if has(a.Address) {
				return address, "the node " + n.Name, nil
			}
		}
	}
	var services corev1.ServiceList
	if err := p.Reader.List(ctx, &services); err != nil {
		return "", "", fmt.Errorf("listing Services: %w", err)
	}
	for _, s := range services.Items {
		for _, in := range s.Status.LoadBalancer.Ingress {
			if has(in.IP) {
				return address, fmt.Sprintf("the Service %s/%s", s.Namespace, s.Name), nil
			}
		}
	}
	return "", "", nil
}

// refuseTaken checks the addresses of a VM that has just got its first ones. It reports whether
// the VM must not be used, at least for now.
func (p *pass) refuseTaken(ctx context.Context, e *v1alpha1.VMStatus, node string, vmid int, addrs []string) bool {
	address, by, err := p.takenBy(ctx, e.Name, addrs)
	if err != nil {
		vmLog(ctx, e).Info("can't tell whether the VM's address is free; trying again", "error", err.Error())
		e.Message = fmt.Sprintf("waiting to check that nothing else in the cluster has its address: %v", err)
		p.busy = true
		return true
	}
	if address == "" {
		return false
	}
	e.TakenAddress = address
	e.Phase = v1alpha1.VMPhaseFailed
	e.Message = fmt.Sprintf("its DHCP server gave it %s, which %s has; it is powered off and replaced later. Leave this address out of the DHCP range", address, by)
	if address == e.AssignedAddress {
		e.Message = fmt.Sprintf("its static address %s is one that %s has; it is powered off and replaced later. Leave this address out of the range in the CloudInitConfig", address, by)
	}
	p.powerOff(ctx, e, node, vmid)
	return true
}

// holdTaken keeps a VM with a taken address off until it's time to replace it.
func (p *pass) holdTaken(ctx context.Context, e *v1alpha1.VMStatus, obs *observedVM) {
	since := createdAt(*e, p.now())
	if e.StartedAt != nil {
		since = e.StartedAt.Time
	}
	if p.now().Sub(since) >= takenRetry {
		e.Phase = v1alpha1.VMPhaseDeleting
		p.busy = true
		return
	}
	p.recheckIn(since.Add(takenRetry).Sub(p.now()))
	running, err := p.isRunning(ctx, obs, int(e.VMID))
	if err != nil {
		vmLog(ctx, e).Info("can't tell whether the VM is off; trying again", "error", err.Error())
		p.busy = true
		return
	}
	if running {
		p.powerOff(ctx, e, obs.res.Node, int(e.VMID))
	}
}

// powerOff doesn't ask the guest: one that shuts down gives its address back to the DHCP server.
func (p *pass) powerOff(ctx context.Context, e *v1alpha1.VMStatus, node string, vmid int) {
	p.busy = true // the next pass makes sure that it's off
	upid, err := p.Proxmox.StopVM(ctx, node, vmid)
	if err == nil {
		_, err = p.follow(ctx, vmid, "powering the VM off", upid)
	}
	if err != nil && !proxmox.IsTransient(err) {
		p.errs = append(p.errs, fmt.Errorf("VM %s: powering it off, because its address is taken: %w", e.Name, err))
	}
}
