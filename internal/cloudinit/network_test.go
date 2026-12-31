package cloudinit

import (
	"net/netip"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestNetworkConfig(t *testing.T) {
	a := StaticAddress{Address: netip.MustParsePrefix("192.0.2.10/24"), Gateway: netip.MustParseAddr("192.0.2.1")}
	want := `version: 1
config:
  - type: physical
    name: eth0
    mac_address: "bc:24:11:00:00:01"
    subnets:
      - type: static
        address: 192.0.2.10/24
        gateway: 192.0.2.1
`
	if got := string(NetworkConfig([]Interface{{MAC: "BC:24:11:00:00:01", Static: &a}})); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	a.Nameservers = []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("192.0.2.54")}
	got := NetworkConfig([]Interface{{MAC: "BC:24:11:00:00:01", Static: &a}})
	if want += "        dns_nameservers:\n          - 192.0.2.53\n          - 192.0.2.54\n"; string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	extra := StaticAddress{Address: netip.MustParsePrefix("198.51.100.10/24")}
	got = NetworkConfig([]Interface{{MAC: "BC:24:11:00:00:01"}, {MAC: "BC:24:11:00:00:02", MTU: 9000, Static: &extra}})
	want = `version: 1
config:
  - type: physical
    name: eth0
    mac_address: "bc:24:11:00:00:01"
    subnets:
      - type: dhcp
  - type: physical
    name: eth1
    mac_address: "bc:24:11:00:00:02"
    mtu: 9000
    subnets:
      - type: static
        address: 198.51.100.10/24
`
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if err := yaml.Unmarshal(got, new(map[string]any)); err != nil {
		t.Error(err)
	}
}
