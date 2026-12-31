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
	if got := string(NetworkConfig("BC:24:11:00:00:01", a)); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	a.Nameservers = []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("192.0.2.54")}
	got := NetworkConfig("BC:24:11:00:00:01", a)
	if want += "        dns_nameservers:\n          - 192.0.2.53\n          - 192.0.2.54\n"; string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if err := yaml.Unmarshal(got, new(map[string]any)); err != nil {
		t.Error(err)
	}
}
