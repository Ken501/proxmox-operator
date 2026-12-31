package cloudinit

import (
	"fmt"
	"net/netip"
	"strings"
)

// StaticAddress is an IPv4 address that a VM has without asking a DHCP server.
type StaticAddress struct {
	Address     netip.Prefix
	Gateway     netip.Addr
	Nameservers []netip.Addr
}

// NetworkConfig returns the NoCloud network-config that gives the interface with this MAC address
// a static address.
func NetworkConfig(mac string, a StaticAddress) []byte {
	var b strings.Builder
	// Version 1 also goes through every renderer of cloud-init: netplan, NetworkManager and
	// ifcfg files. It names the interface, whose name differs between images otherwise.
	fmt.Fprintf(&b, `version: 1
config:
  - type: physical
    name: eth0
    mac_address: %q
    subnets:
      - type: static
        address: %s
        gateway: %s
`, strings.ToLower(mac), a.Address, a.Gateway)
	if len(a.Nameservers) > 0 {
		b.WriteString("        dns_nameservers:\n")
		for _, ns := range a.Nameservers {
			fmt.Fprintf(&b, "          - %s\n", ns)
		}
	}
	return []byte(b.String())
}
