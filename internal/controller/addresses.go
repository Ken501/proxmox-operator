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

// Static addresses of a VM in its description: of the first interface, and of the others with
// commas between them.
const (
	descAddress        = "pvekit.dev/address"
	descExtraAddresses = "pvekit.dev/extra-addresses"
)

// ipRange is a range of addresses, both ends included.
type ipRange struct{ first, last netip.Addr }

// ipv4Range is a checked IPv4Spec, or an ExtraIPv4Spec, which has no gateway.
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
	return &out, out.parse(spec.Addresses)
}

// parseExtraIPv4Spec does so for an extra network, whose first address says which network it is.
func parseExtraIPv4Spec(spec *v1alpha1.ExtraIPv4Spec) (*ipv4Range, error) {
	var out ipv4Range
	first, _, _ := strings.Cut(spec.Addresses[0], "-")
	ip, err := parseIPv4(first)
	if err != nil {
		return nil, fmt.Errorf("addresses: %w", err)
	}
	if out.subnet, err = ip.Prefix(int(spec.Prefix)); err != nil {
		return nil, fmt.Errorf("prefix: %w", err)
	}
	return &out, out.parse(spec.Addresses)
}

// parse reads the ranges, which must be in the subnet.
func (r *ipv4Range) parse(addresses []string) error {
	for _, s := range addresses {
		from, to, isRange := strings.Cut(s, "-")
		if !isRange {
			to = from
		}
		first, err := parseIPv4(from)
		last := first
		if err == nil {
			last, err = parseIPv4(to)
		}
		switch {
		case err != nil:
			return fmt.Errorf("addresses: %w", err)
		case last.Less(first):
			return fmt.Errorf("addresses: %s ends before it begins", s)
		case !r.subnet.Contains(first) || !r.subnet.Contains(last):
			return fmt.Errorf("addresses: %s isn't within the network %s", s, r.subnet)
		}
		r.ranges = append(r.ranges, ipRange{first, last})
	}
	return nil
}

// networkRanges returns the ranges of a CloudInitConfig: of its first network, nil with DHCP, and
// of the extra ones.
func networkRanges(spec *v1alpha1.CloudInitConfigSpec) (first *ipv4Range, extra []*ipv4Range, err error) {
	if v4 := spec.Network.IPv4; v4 != nil {
		if first, err = parseIPv4Spec(v4); err != nil {
			return nil, nil, fmt.Errorf("network.ipv4: %w", err)
		}
	}
	for i := range spec.ExtraNetworks {
		r, err := parseExtraIPv4Spec(&spec.ExtraNetworks[i].IPv4)
		if err != nil {
			return nil, nil, fmt.Errorf("extraNetworks[%d].ipv4: %w", i, err)
		}
		extra = append(extra, r)
	}
	return first, extra, nil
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

// newAddresses returns the static addresses for another VM: of its first interface, "" with DHCP,
// and of the extra ones. A *addressError means that there is none for now.
func (p *pass) newAddresses(ctx context.Context) (address string, extra []string, err error) {
	first, others, err := networkRanges(&p.cic.Spec)
	if err != nil { // the CloudInitConfig would not be Ready
		return "", nil, &addressError{err.Error()}
	}
	if first == nil && len(others) == 0 {
		return "", nil, nil
	}
	if p.usedAddresses == nil {
		if p.usedAddresses, err = p.addressesInUse(ctx); err != nil {
			return "", nil, err
		}
	}
	take := func(r *ipv4Range, field string) (string, error) {
		ip, ok := r.free(p.usedAddresses)
		if !ok {
			return "", &addressError{fmt.Sprintf("all addresses of CloudInitConfig %s (%s.ipv4.addresses) are in use", p.cic.Name, field)}
		}
		p.usedAddresses[ip] = true
		return ip.String(), nil
	}
	if first != nil {
		if address, err = take(first, "network"); err != nil {
			return "", nil, err
		}
	}
	for i, r := range others {
		ip, err := take(r, fmt.Sprintf("extraNetworks[%d]", i))
		if err != nil {
			return "", nil, err
		}
		extra = append(extra, ip)
	}
	return address, extra, nil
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
			add(e.ExtraAddresses...)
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
		address, extra := recordedAddresses(cfg)
		add(address)
		add(extra...)
	})
	if len(errs) > 0 {
		// An address given twice would disturb both VMs.
		ctrl.LoggerFrom(ctx).Info("can't tell which addresses are free", "error", errors.Join(errs...).Error())
		return nil, &addressError{fmt.Sprintf("can't tell which addresses are free, because the static address of a VM can't be read: %v", errs[0])}
	}
	return used, nil
}

// sharesAddress returns the VM that has a static address of a new VM too, and keeps it. That happens
// when a pool's status is lost while a VM is cloned: nobody can see the VM and its address until the
// clone is done.
func (p *pass) sharesAddress(ctx context.Context, e *v1alpha1.VMStatus) (string, error) {
	mine := e.ExtraAddresses
	if e.AssignedAddress != "" {
		mine = append(slices.Clone(mine), e.AssignedAddress)
	}
	if len(mine) == 0 {
		return "", nil
	}
	var pools v1alpha1.VMNodePoolList
	if err := p.Reader.List(ctx, &pools); err != nil {
		return "", fmt.Errorf("listing VMNodePools: %w", err)
	}
	vms := slices.Clone(p.nodePool.Status.VMs)
	for _, np := range pools.Items {
		if np.Name != p.nodePool.Name {
			vms = append(vms, np.Status.VMs...)
		}
	}
	for _, o := range vms {
		// Of two new ones, the one with the lower VMID keeps it.
		if o.VMID == e.VMID || o.Phase == v1alpha1.VMPhaseCreating && o.VMID > e.VMID {
			continue
		}
		if slices.Contains(mine, o.AssignedAddress) || slices.ContainsFunc(o.ExtraAddresses, func(a string) bool { return slices.Contains(mine, a) }) {
			return o.Name, nil
		}
	}
	return "", nil
}

// addressLines are the lines of a VM's description with its static addresses.
func addressLines(address string, extra []string) string {
	lines := ""
	if address != "" {
		lines = descAddress + ": " + address + "\n"
	}
	if len(extra) > 0 {
		lines += descExtraAddresses + ": " + strings.Join(extra, ",") + "\n"
	}
	return lines
}

// recordedAddresses returns the static addresses in a VM's description, which people can edit.
func recordedAddresses(cfg proxmox.VMConfig) (address string, extra []string) {
	values := descriptionValues(cfg["description"])
	if ip, err := parseIPv4(values[descAddress]); err == nil {
		address = ip.String()
	}
	for text := range strings.SplitSeq(values[descExtraAddresses], ",") {
		if ip, err := parseIPv4(text); err == nil && len(extra) < maxAddresses {
			extra = append(extra, ip.String())
		}
	}
	return address, extra
}

// keepsAddresses reports whether the status has a static address for each interface that needs
// one. The API server drops what its CRD doesn't have, and nothing would know the addresses.
func (p *pass) keepsAddresses(e *v1alpha1.VMStatus) bool {
	return (p.cic.Spec.Network.IPv4 == nil || e.AssignedAddress != "") && len(e.ExtraAddresses) == len(p.cic.Spec.ExtraNetworks)
}

// interfaces returns how the VM sets up its network interfaces, nil when cloud-init's own way will
// do: one interface with DHCP. fits is false when the CloudInitConfig has changed since the
// addresses were chosen, so that the VM can't be built with them.
func (p *pass) interfaces(e *v1alpha1.VMStatus, cfg proxmox.VMConfig) (out []cloudinit.Interface, fits bool) {
	first, extra, err := networkRanges(&p.cic.Spec)
	if err != nil || len(extra) != len(e.ExtraAddresses) || (first == nil) != (e.AssignedAddress == "") {
		return nil, false
	}
	if first == nil && len(extra) == 0 {
		return nil, true
	}
	static := func(r *ipv4Range, address string) *cloudinit.StaticAddress {
		ip, err := parseIPv4(address)
		if err != nil || !r.contains(ip) {
			return nil
		}
		return &cloudinit.StaticAddress{Address: netip.PrefixFrom(ip, r.subnet.Bits()), Gateway: r.gateway, Nameservers: r.nameservers}
	}
	out = []cloudinit.Interface{{MAC: macOf(cfg["net0"]), MTU: ptrValue(p.cic.Spec.Network.MTU)}}
	if first != nil {
		if out[0].Static = static(first, e.AssignedAddress); out[0].Static == nil {
			return nil, false
		}
	}
	for i, r := range extra {
		a := static(r, e.ExtraAddresses[i])
		if a == nil {
			return nil, false
		}
		out = append(out, cloudinit.Interface{MAC: macOf(cfg[fmt.Sprintf("net%d", i+1)]), MTU: ptrValue(p.cic.Spec.ExtraNetworks[i].MTU), Static: a})
	}
	return out, true
}
