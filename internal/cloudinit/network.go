package cloudinit

import (
	"fmt"
	"net/netip"
	"strings"
)

// StaticAddress is an IPv4 address that a VM has without asking a DHCP server.
type StaticAddress struct {
	Address     netip.Prefix
	Gateway     netip.Addr // the zero value for none
	Nameservers []netip.Addr
}

// Interface is a network interface of a VM.
type Interface struct {
	MAC    string
	MTU    int32          // 0 leaves it to the network card and DHCP
	Static *StaticAddress // nil means DHCP
}

// NetworkConfig returns the NoCloud network-config that sets up a VM's interfaces, and calls them
// eth0, eth1 and so on.
func NetworkConfig(interfaces []Interface) []byte {
	var b strings.Builder
	// Version 1 also goes through every renderer of cloud-init: netplan, NetworkManager and
	// ifcfg files. It names the interfaces, whose names differ between images otherwise.
	b.WriteString("version: 1\nconfig:\n")
	for i, iface := range interfaces {
		fmt.Fprintf(&b, "  - type: physical\n    name: eth%d\n    mac_address: %q\n", i, strings.ToLower(iface.MAC))
		if iface.MTU > 0 {
			fmt.Fprintf(&b, "    mtu: %d\n", iface.MTU)
		}
		b.WriteString("    subnets:\n")
		a := iface.Static
		if a == nil {
			b.WriteString("      - type: dhcp\n")
			continue
		}
		fmt.Fprintf(&b, "      - type: static\n        address: %s\n", a.Address)
		if a.Gateway.IsValid() {
			fmt.Fprintf(&b, "        gateway: %s\n", a.Gateway)
		}
		if len(a.Nameservers) > 0 {
			b.WriteString("        dns_nameservers:\n")
			for _, ns := range a.Nameservers {
				fmt.Fprintf(&b, "          - %s\n", ns)
			}
		}
	}
	return []byte(b.String())
}
