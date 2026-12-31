package controller

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// The firewall that Proxmox has for each VM.

const (
	// firewallOn makes Proxmox filter the traffic of a network device.
	firewallOn = ",firewall=1"
	// ruleMark begins the comment of the operator's rules. Others are left alone.
	ruleMark = "pvekit"

	// firewallCheckEvery is how often the firewall of a running VM is compared.
	firewallCheckEvery = 30 * time.Minute
	firewallRetry      = time.Minute
)

// firewallCheck is the last look at a VM's firewall.
type firewallCheck struct {
	vm      string
	version int64 // generation of the CloudInitConfig
	next    time.Time
	problem string
}

// firewallRules returns the rules as Proxmox has them, or what is wrong with them.
func firewallRules(f *v1alpha1.Firewall) ([]proxmox.FirewallRule, error) {
	if f == nil {
		return nil, nil
	}
	var rules []proxmox.FirewallRule
	for i, r := range f.Rules {
		rule := proxmox.FirewallRule{
			Type: strings.ToLower(string(r.Direction)), Action: strings.ToUpper(string(r.Action)), Enable: 1, Proto: r.Protocol, Comment: ruleMark,
		}
		if r.Comment != "" {
			rule.Comment += ": " + strings.TrimSpace(r.Comment)
		}
		var ports []string
		for _, port := range r.Ports {
			first, last, isRange := strings.Cut(port, "-")
			a, errA := strconv.ParseUint(first, 10, 16)
			b := a
			var errB error
			if isRange {
				b, errB = strconv.ParseUint(last, 10, 16)
			}
			if errA != nil || errB != nil || a == 0 || b < a {
				return nil, fmt.Errorf("firewall.rules[%d].ports: %q isn't a port or a range of ports", i, port)
			}
			ports = append(ports, strings.Replace(port, "-", ":", 1))
		}
		rule.Dport = strings.Join(ports, ",")
		v6 := false
		for n, peer := range r.Peers {
			network, err := netip.ParsePrefix(peer)
			if err != nil {
				var ip netip.Addr
				if ip, err = netip.ParseAddr(peer); err == nil && ip.Zone() == "" {
					network = netip.PrefixFrom(ip, ip.BitLen())
				}
			}
			if !network.IsValid() || network.Masked() != network {
				return nil, fmt.Errorf("firewall.rules[%d].peers: %q isn't an address or a network such as 192.0.2.0/24", i, peer)
			}
			if n > 0 && network.Addr().Is6() != v6 {
				return nil, fmt.Errorf("firewall.rules[%d].peers has IPv4 and IPv6 addresses: Proxmox needs a rule for each", i)
			}
			v6 = network.Addr().Is6()
		}
		if peers := strings.Join(r.Peers, ","); r.Direction == v1alpha1.FirewallOut {
			rule.Dest = peers
		} else {
			rule.Source = peers
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

// ours reports whether the operator made a rule.
func ours(r proxmox.FirewallRule) bool {
	return r.Comment == ruleMark || strings.HasPrefix(r.Comment, ruleMark+":")
}

// sameRule compares what the operator sets.
func sameRule(a, b proxmox.FirewallRule) bool {
	return a.Type == b.Type && a.Action == b.Action && a.Enable == b.Enable && a.Proto == b.Proto && a.Source == b.Source && a.Dest == b.Dest &&
		a.Dport == b.Dport && a.Comment == b.Comment && a.Macro == "" && a.Iface == "" && a.Sport == "" && a.ICMPType == ""
}

// setFirewall makes a VM's firewall as wanted, and reports whether it was different. Rules that
// others made stay, after the operator's.
func (p *pass) setFirewall(ctx context.Context, firewall string, f *v1alpha1.Firewall) (bool, error) {
	want, err := firewallRules(f)
	if err != nil {
		return false, err
	}
	have, err := p.Proxmox.FirewallRules(ctx, firewall)
	if err != nil {
		return false, fmt.Errorf("reading the rules: %w", err)
	}
	changed := false
	// They are the first ones, unless someone moved them or added one before them.
	if n := len(want); len(have) < n || !slices.EqualFunc(have[:n], want, sameRule) || slices.ContainsFunc(have[n:], ours) {
		changed = true
		// The new rules first, so that there is no moment without any. Each is added at the top.
		for _, rule := range slices.Backward(want) {
			if err := p.Proxmox.AddFirewallRule(ctx, firewall, rule); err != nil {
				return changed, fmt.Errorf("adding the rule %q: %w", rule.Comment, err)
			}
		}
		for range len(have) + 1 {
			if have, err = p.Proxmox.FirewallRules(ctx, firewall); err != nil {
				return changed, fmt.Errorf("reading the rules: %w", err)
			}
			old := -1
			for i := len(want); i < len(have); i++ {
				if ours(have[i]) {
					old = i
				}
			}
			if old < 0 {
				break
			}
			if err := p.Proxmox.DeleteFirewallRule(ctx, firewall, have[old]); err != nil {
				return changed, fmt.Errorf("deleting an old rule: %w", err)
			}
		}
	}
	options, err := p.Proxmox.FirewallOptions(ctx, firewall)
	if err != nil {
		return changed, fmt.Errorf("reading the options: %w", err)
	}
	on := proxmox.Int(1)
	in, out := strings.ToUpper(string(f.DefaultIn)), strings.ToUpper(string(f.DefaultOut))
	if options.PolicyIn != in || options.PolicyOut != out || ptrValue(options.Enable) != on || ptrValue(options.DHCP) != on || ptrValue(options.NDP) != on {
		changed = true
		if err := p.Proxmox.SetFirewallOptions(ctx, firewall, proxmox.FirewallOptions{Enable: &on, PolicyIn: in, PolicyOut: out, DHCP: &on, NDP: &on}); err != nil {
			return changed, fmt.Errorf("setting the options: %w", err)
		}
	}
	return changed, nil
}

// keepFirewall brings changes of the rules to a running VM, and puts back what was changed in
// Proxmox. VMs that were made without a firewall don't get one while they run.
func (p *pass) keepFirewall(ctx context.Context, e *v1alpha1.VMStatus, node string, vmid int, cfg proxmox.VMConfig) {
	want := p.cic.Spec.Firewall
	if want == nil || !strings.Contains(cfg["net0"], firewallOn) {
		return
	}
	p.mu.Lock()
	last := p.firewalls[vmid]
	p.mu.Unlock()
	if last.vm != e.Name || last.version != p.cic.Generation || !p.now().Before(last.next) {
		known := last.vm == e.Name
		last = firewallCheck{vm: e.Name, version: p.cic.Generation, next: p.now().Add(firewallCheckEvery)}
		changed, err := p.setFirewall(ctx, proxmox.GuestFirewall(node, "qemu", int64(vmid)), want)
		switch {
		case err != nil:
			last.next, last.problem = p.now().Add(firewallRetry), fmt.Sprintf("setting up the firewall: %v", err)
			vmLog(ctx, e).Info("can't set up the VM's firewall; trying again", "error", err.Error())
			if !proxmox.IsTransient(err) {
				p.event(ctx, e, warning, "FirewallFailed", "VM %s (VMID %d): %s", e.Name, vmid, last.problem)
			}
		case changed && known:
			p.event(ctx, e, normal, "FirewallUpdated", "updated the firewall of VM %s (VMID %d)", e.Name, vmid)
		}
		p.mu.Lock()
		p.firewalls[vmid] = last
		p.mu.Unlock()
	}
	if last.problem != "" && e.Message == "" {
		e.Message = last.problem
	}
}
