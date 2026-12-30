package proxmox

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

func TestSDN(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := map[string]string{
			"/api2/json/cluster/sdn/zones?pending=1":           `[{"zone":"z","type":"vlan","mtu":1450,"state":"changed","pending":{"mtu":1400}}]`,
			"/api2/json/cluster/sdn/vnets?pending=1":           `[{"vnet":"v","zone":"z","tag":7}]`,
			"/api2/json/cluster/sdn/vnets/v/subnets?pending=1": `[{"subnet":"z-192.0.2.0-24","dhcp-range":[],"state":"deleted","pending":{}}]`,
			"/api2/json/nodes/pve1/sdn/zones":                  `[{"zone":"z","status":"error"}]`,
			"/api2/json/nodes/pve1/sdn/zones/z/content":        `[{"vnet":"v","status":"error","statusmsg":"m"}]`,
		}[r.URL.String()]
		if !ok {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":` + answer + `}`))
	})
	ctx := context.Background()
	check := func(what string, got any, err error, want any) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, %v", what, got, err)
		}
	}
	os, err := c.SDNZones(ctx)
	check("zones", os, err, []SDNObject{{Values: VMConfig{"zone": "z", "type": "vlan", "mtu": "1450"}, State: "changed", Pending: VMConfig{"mtu": "1400"}}})
	os, err = c.SDNVnets(ctx)
	check("networks", os, err, []SDNObject{{Values: VMConfig{"vnet": "v", "zone": "z", "tag": "7"}}})
	os, err = c.SDNSubnets(ctx, "v")
	check("subnets", os, err, []SDNObject{{Values: VMConfig{"subnet": "z-192.0.2.0-24", "dhcp-range": "[]"}, State: "deleted", Pending: VMConfig{}}})
	ss, err := c.SDNZoneStatus(ctx, "pve1")
	check("the state of zones", ss, err, []SDNStatus{{Zone: "z", Status: "error"}})
	ss, err = c.SDNVnetStatus(ctx, "pve1", "z")
	check("the state of networks", ss, err, []SDNStatus{{Vnet: "v", Status: "error", Message: "m"}})
}
