package proxmox

import (
	"context"
	"net/http"
	"testing"
)

func TestHardware(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := map[string]string{
			"/api2/json/nodes/pve1/disks/list": `[{"devpath":"/dev/sda","size":250,"health":"PASSED","wearout":97,"osdid-list":null},{"devpath":"/dev/sdb","wearout":"N/A","osdid-list":["0"]},{"devpath":"/dev/sdc","wearout":"98"},{"devpath":"/dev/sdd"}]`,
			"/api2/json/nodes/pve1/network":    `[{"iface":"vmbr0","type":"bridge","active":1,"bridge_ports":"eno1","cidr":"192.0.2.1/24"},{"iface":"vmbr0.7","type":"vlan","vlan-id":"7","vlan-raw-device":"vmbr0"},{"iface":"bond0","type":"bond","slaves":"eno1 eno2"},{"iface":"vmbr1","type":"OVSBridge","ovs_ports":"eno3"}]`,
		}[r.URL.Path]
		if !ok {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":` + answer + `}`))
	})
	ds, err := c.Disks(context.Background(), "pve1")
	if err != nil || len(ds) != 4 || ds[0].Wearout != (Wearout{true, 97}) || ds[1].Wearout.Known || ds[2].Wearout.Left != 98 || ds[3].Wearout.Known || ds[1].OSDs[0] != "0" || ds[0].Size != 250 {
		t.Errorf("disks = %+v, %v", ds, err)
	}
	is, err := c.Interfaces(context.Background(), "pve1")
	if err != nil || len(is) != 4 || is[2].BondPorts != "eno1 eno2" || is[3].OVSPorts != "eno3" || is[0].Active != 1 || is[0].BridgePorts != "eno1" || is[1].VLAN != 7 || is[1].VLANDevice != "vmbr0" {
		t.Errorf("interfaces = %+v, %v", is, err)
	}
}
