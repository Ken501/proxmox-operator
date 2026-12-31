package controller

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Static addresses from the range of a CloudInitConfig. An address is recorded in the VM's status
// and in its description in Proxmox before the VM exists, so it is never given twice: not by
// CloudInitConfigs whose ranges overlap, and not when a status is lost. VMNodePools are reconciled
// one after another.

// descAddress is the static address of a VM, in its description.
const descAddress = "pvekit.dev/address"

// ipRange is a range of addresses, both ends included.
type ipRange struct{ first, last netip.Addr }

// ipv4Range is a checked IPv4Spec.
type ipv4Range struct {
	ranges      []ipRange
	subnet      netip.Prefix
	gateway     netip.Addr
	nameservers []netip.Addr
}

func parseIPv4(s string) (netip.Addr, error) {
	ip, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || !ip.Is4() {
		return ip, fmt.Errorf("%q isn't an IPv4 address", s)
	}
	return ip, nil
}

// parseIPv4Spec checks what the CRD can't.
func parseIPv4Spec(spec *v1alpha1.IPv4Spec) (*ipv4Range, error) {
	var out ipv4Range
	var err error
	if out.gateway, err = parseIPv4(spec.Gateway); err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	if out.subnet, err = out.gateway.Prefix(int(spec.Prefix)); err != nil {
		return nil, fmt.Errorf("prefix: %w", err)
	}
	for _, s := range spec.Nameservers {
		ns, err := parseIPv4(s)
		if err != nil {
			return nil, fmt.Errorf("nameservers: %w", err)
		}
		out.nameservers = append(out.nameservers, ns)
	}
	for _, s := range spec.Addresses {
		from, to, isRange := strings.Cut(s, "-")
		if !isRange {
			to = from
		}
		var r ipRange
		if r.first, err = parseIPv4(from); err == nil {
			r.last, err = parseIPv4(to)
		}
		switch {
		case err != nil:
			return nil, fmt.Errorf("addresses: %w", err)
		case r.last.Less(r.first):
			return nil, fmt.Errorf("addresses: %s ends before it begins", s)
		case !out.subnet.Contains(r.first) || !out.subnet.Contains(r.last):
			return nil, fmt.Errorf("addresses: %s isn't within %s, the network of the gateway", s, out.subnet)
		}
		out.ranges = append(out.ranges, r)
	}
	return &out, nil
}

// contains reports whether an address is in the range.
func (r *ipv4Range) contains(ip netip.Addr) bool {
	return slices.ContainsFunc(r.ranges, func(r ipRange) bool { return !ip.Less(r.first) && !r.last.Less(ip) })
}

// free returns the first address that isn't in use. The network's own address and its broadcast
// address are nobody's, and the gateway and the nameservers have theirs.
func (r *ipv4Range) free(used map[netip.Addr]bool) (netip.Addr, bool) {
	for _, part := range r.ranges {
		for ip := part.first; ip.IsValid() && !part.last.Less(ip); ip = ip.Next() {
			reserved := ip == r.gateway || slices.Contains(r.nameservers, ip) || ip == r.subnet.Masked().Addr() || !r.subnet.Contains(ip.Next())
			if !used[ip] && !reserved {
				return ip, true
			}
		}
	}
	return netip.Addr{}, false
}

// addressError says that a VM can't be created because no address is free.
type addressError struct{ text string }

func (e *addressError) Error() string { return e.text }

// newAddress returns the static address for another VM, "" with DHCP. A *addressError error means
// that there is none for now.
func (p *pass) newAddress(ctx context.Context) (string, error) {
	spec := p.cic.Spec.Network.IPv4
	if spec == nil {
		return "", nil
	}
	r, err := parseIPv4Spec(spec)
	if err != nil { // the CloudInitConfig would not be Ready
		return "", &addressError{"network.ipv4: " + err.Error()}
	}
	if p.usedAddresses == nil {
		if p.usedAddresses, err = p.addressesInUse(ctx); err != nil {
			return "", err
		}
	}
	ip, ok := r.free(p.usedAddresses)
	if !ok {
		return "", &addressError{fmt.Sprintf("all addresses of CloudInitConfig %s (network.ipv4.addresses) are in use", p.cic.Name)}
	}
	p.usedAddresses[ip] = true
	return ip.String(), nil
}

// addressesInUse returns the addresses that a new VM must not get, as far as the operator can know.
func (p *pass) addressesInUse(ctx context.Context) (map[netip.Addr]bool, error) {
	used := map[netip.Addr]bool{}
	add := func(texts ...string) {
		for _, text := range texts {
			if ip, err := netip.ParseAddr(text); err == nil {
				used[ip.Unmap()] = true
			}
		}
	}
	type vm struct {
		id   int
		name string
	}
	recorded := map[vm]bool{} // with the name, since a VMID is used again
	addVMs := func(vms []v1alpha1.VMStatus) {
		for _, e := range vms {
			recorded[vm{int(e.VMID), e.Name}] = true
			add(e.AssignedAddress)
			add(e.Addresses...)
		}
	}
	// Not from the cache: another pool may have given an address a moment ago.
	var pools v1alpha1.VMNodePoolList
	if err := p.Reader.List(ctx, &pools); err != nil {
		return nil, fmt.Errorf("listing VMNodePools, for the addresses in use: %w", err)
	}
	for _, np := range pools.Items {
		addVMs(np.Status.VMs)
	}
	addVMs(p.nodePool.Status.VMs)

	var nodes corev1.NodeList
	if err := p.Reader.List(ctx, &nodes); err != nil {
		return nil, fmt.Errorf("listing nodes, for the addresses in use: %w", err)
	}
	for _, n := range nodes.Items {
		for _, a := range n.Status.Addresses {
			add(a.Address)
		}
	}
	if p.CheckAddresses { // otherwise the operator may not list Services
		var services corev1.ServiceList
		if err := p.Reader.List(ctx, &services); err != nil {
			return nil, fmt.Errorf("listing Services, for the addresses in use: %w", err)
		}
		for _, s := range services.Items {
			for _, in := range s.Status.LoadBalancer.Ingress {
				add(in.IP)
			}
		}
	}

	// VMs that no status has: of a pool restored without its status, or of another cluster.
	var unknown []proxmox.Resource
	for _, res := range p.guests {
		ours := res.Pool == p.Pool || slices.Contains(tagsOf(res.Tags), managedTag)
		if res.Type == "qemu" && !res.IsTemplate() && ours && !recorded[vm{int(res.VMID), res.Name}] {
			unknown = append(unknown, res)
		}
	}
	var mu sync.Mutex
	var errs []error
	inParallel(len(unknown), func(i int) {
		res := unknown[i]
		vmid := int(res.VMID)
		var cfg proxmox.VMConfig
		err := errors.New("its node is offline or doesn't answer")
		if online(p.nodes, res.Node) {
			cfg, err = p.Proxmox.VMConfig(ctx, res.Node, vmid)
		}
		if err != nil && p.gone(ctx, vmid, err) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("VM %d on %s: %w", vmid, res.Node, err))
			return
		}
		add(descriptionValues(cfg["description"])[descAddress])
	})
	if len(errs) > 0 {
		// An address given twice would disturb both VMs.
		ctrl.LoggerFrom(ctx).Info("can't tell which addresses are free", "error", errors.Join(errs...).Error())
		return nil, &addressError{fmt.Sprintf("can't tell which addresses are free, because the static address of a VM can't be read: %v", errs[0])}
	}
	return used, nil
}

// addressLine is the line of a VM's description with its static address.
func addressLine(address string) string {
	if address == "" {
		return ""
	}
	return descAddress + ": " + address + "\n"
}

// recordedAddress returns the static address in a VM's description, or "".
func recordedAddress(cfg proxmox.VMConfig) string {
	ip, err := parseIPv4(descriptionValues(cfg["description"])[descAddress])
	if err != nil {
		return ""
	}
	return ip.String()
}

// staticAddress returns the static address that a VM gets with its ISO, nil with DHCP. fits is
// false when the CloudInitConfig has changed since the address was chosen, so that the VM can't be
// built with it.
func (p *pass) staticAddress(e *v1alpha1.VMStatus) (a *cloudinit.StaticAddress, fits bool) {
	spec := p.cic.Spec.Network.IPv4
	if spec == nil {
		return nil, e.AssignedAddress == ""
	}
	r, err := parseIPv4Spec(spec)
	if err != nil {
		return nil, false
	}
	ip, err := parseIPv4(e.AssignedAddress)
	if err != nil || !r.contains(ip) {
		return nil, false
	}
	return &cloudinit.StaticAddress{Address: netip.PrefixFrom(ip, r.subnet.Bits()), Gateway: r.gateway, Nameservers: r.nameservers}, true
}
