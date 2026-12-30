package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/go-logr/logr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func sdnExample() *fakePVE {
	pve := example() // pve1 is online, pve2 isn't
	pve.resources = append(pve.resources, proxmox.Resource{Type: "node", Node: "pve3", Status: "online"})
	pve.status = append(pve.status, proxmox.ClusterStatus{Type: "node", Name: "pve3", Online: 1})
	pve.sdnZones = `[{"zone":"a","type":"vlan","bridge":"vmbr0","digest":"x"},{"zone":"b","type":"vxlan","mtu":1450,"state":"changed","pending":{"mtu":1400,"peers":"deleted","nodes":"pve1"},"peers":"p"},
		{"zone":"c","type":"simple","state":"new","pending":{"dhcp":"dnsmasq"}},{"zone":"d","type":"simple"},{"zone":"e","type":"simple"}]`
	pve.sdnVnets = `[{"vnet":"one","type":"vnet","zone":"a","tag":20,"alias":"first"},{"vnet":"two","type":"vnet","zone":"a"},{"vnet":"three","type":"vnet","state":"new","pending":{"zone":"c","tag":7,"alias":"x","vlanaware":1}},
		{"vnet":"four","type":"vnet","zone":"a","state":"deleted","pending":{}},{"vnet":"five","type":"vnet","zone":"a","tag":1,"state":"changed","pending":{"tag":2}}]`
	pve.sdnSubnets = map[string]string{
		"one":  `[{"subnet":"a-192.0.2.0-24","id":"a-192.0.2.0-24","cidr":"192.0.2.0/24","network":"192.0.2.0","mask":"24","zone":"a","vnet":"one","type":"subnet","gateway":"192.0.2.1","dhcp-range":[{"start-address":"192.0.2.5","end-address":"192.0.2.9"}]}]`,
		"two":  `[{"subnet":"a-198.51.100.0-24","cidr":"198.51.100.0/24","dhcp-range":[],"state":"new","type":"subnet","vnet":"two","pending":{"gateway":"198.51.100.1"}}]`,
		"five": `[{"cidr":"203.0.113.0/25","dhcp-range":[]},{"cidr":"203.0.113.128/25","state":"new","pending":{}}]`,
	}
	pve.sdnStatus = map[string]string{
		"pve1": `[{"zone":"a","status":"available"},{"zone":"b","status":"available"},{"zone":"d","status":"pending"}]`,
		"pve3": `[{"zone":"a","status":"available"},{"zone":"b","status":"pending"},{"zone":"d","status":"available"}]`,
	}
	pve.sdnErr = map[string]error{}
	return pve
}

func askSDN(t *testing.T, pve *fakePVE, code int) (o SDN) {
	t.Helper()
	w := get(NewServer(pve, "", nil, nil, logr.Discard()).Handler(), "localhost", "/api/sdn")
	if w.Code != code || strings.Contains(w.Body.String(), "dial") {
		t.Fatalf("= %d %s, want %d", w.Code, w.Body.String(), code)
	}
	if code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &o); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

func states(items []SDNItem) (l []string) {
	for _, i := range items {
		l = append(l, i.Name+" "+string(i.State)+" "+i.Reason)
	}
	return l
}

func TestSDN(t *testing.T) {
	pve := sdnExample()
	o := askSDN(t, pve, 200)
	if got := states(o.Zones); !slices.Equal(got, []string{
		"a healthy ", "b warning changes of it aren't applied yet", "c warning it is new and isn't applied yet",
		"d warning the latest configuration isn't applied on pve1", "e unknown no node says how it is",
	}) {
		t.Errorf("zones = %q", got)
	}
	if got := states(o.Networks); !slices.Equal(got, []string{
		"one healthy ", "two warning changes of its subnets aren't applied yet", "three warning it is new and isn't applied yet",
		"four warning it is deleted, but that isn't applied yet", "five warning changes of it aren't applied yet",
	}) {
		t.Errorf("networks = %q", got)
	}
	if z := o.Zones[0]; z.Kind != "vlan" || !slices.Equal(z.Settings, []Setting{{Name: "bridge", Is: "vmbr0"}}) || z.Changes != nil {
		t.Errorf("zone a = %+v", z)
	}
	if z := o.Zones[1]; !slices.Equal(z.Settings, []Setting{{Name: "mtu", Is: "1450"}, {Name: "peers", Is: "p"}}) ||
		!slices.Equal(z.Changes, []Setting{{"mtu", "1450", "1400"}, {"nodes", "", "pve1"}, {"peers", "p", ""}}) {
		t.Errorf("zone b = %+v", z)
	}
	if z := o.Zones[2]; !slices.Equal(z.Settings, []Setting{{Name: "dhcp", Is: "dnsmasq"}}) || z.Changes != nil {
		t.Errorf("zone c = %+v", z)
	}
	if n := o.Networks[0]; n.Zone != "a" || n.Tag != "20" || n.Comment != "first" || len(n.Settings) != 0 || len(n.Subnets) != 1 ||
		n.Subnets[0].CIDR != "192.0.2.0/24" || n.Subnets[0].State != Healthy || !slices.Equal(n.Subnets[0].Settings, []Setting{{Name: "dhcp-range", Is: "192.0.2.5 to 192.0.2.9"}, {Name: "gateway", Is: "192.0.2.1"}}) {
		t.Errorf("network one = %+v", n)
	}
	if s := o.Networks[1].Subnets[0]; s.State != Warning || !slices.Equal(s.Settings, []Setting{{Name: "gateway", Is: "198.51.100.1"}}) {
		t.Errorf("the new subnet = %+v", s)
	}
	if n := o.Networks[2]; n.Zone != "c" || n.Tag != "7" || n.Comment != "x" || !slices.Equal(n.Settings, []Setting{{Name: "vlanaware", Is: "1"}}) || n.Changes != nil {
		t.Errorf("the new network = %+v", n)
	}
	// The change of the tag is there, as well as the tag in use.
	if n := o.Networks[4]; n.Tag != "1" || !slices.Equal(n.Changes, []Setting{{"tag", "1", "2"}}) {
		t.Errorf("the changed network = %+v", n)
	}
	if s := o.Networks[4].Subnets; len(s) != 2 || len(s[0].Settings) != 0 {
		t.Errorf("a subnet without settings = %+v", s)
	}
	// Proxmox fails for the subnets of a deleted one, and a node that is offline can't answer.
	if slices.Contains(pve.sdnAsked, "four") || slices.Contains(pve.sdnAsked, "pve2") || o.Missing != nil {
		t.Errorf("asked for %q, missing %q", pve.sdnAsked, o.Missing)
	}
}

func TestSDNErrors(t *testing.T) {
	pve := sdnExample()
	pve.sdnStatus["pve1"] = `[{"zone":"a","status":"error"},{"zone":"b","status":"error"}]`
	pve.sdnStatus["pve1 a"] = `[{"vnet":"one","status":"available"},{"vnet":"two","status":"error","statusmsg":"no bridge\n"}]`
	pve.sdnErr = map[string]error{"one": errors.New("dial"), "pve3": errors.New("dial"), "pve1 b": errors.New("dial")}
	o := askSDN(t, pve, 200)
	if o.Zones[0].State != Failed || !strings.HasSuffix(o.Zones[0].Reason, "work on pve1") || o.Zones[1].State != Failed {
		t.Errorf("zones = %q", states(o.Zones))
	}
	if o.Networks[0].State != Healthy || o.Networks[1].State != Failed || o.Networks[1].Reason != "on pve1: no bridge" {
		t.Errorf("networks = %q", states(o.Networks))
	}
	if len(o.Missing) != 2 || !strings.Contains(o.Missing[0], "subnets") || !strings.Contains(o.Missing[1], "on pve3") {
		t.Errorf("missing = %q", o.Missing)
	}

	pve.sdnErr = map[string]error{"zones": &proxmox.APIError{StatusCode: http.StatusForbidden}}
	askSDN(t, pve, http.StatusForbidden)
	pve.sdnErr = map[string]error{"vnets": errors.New("dial")}
	askSDN(t, pve, http.StatusBadGateway)
}

func TestSDNLimits(t *testing.T) {
	pve := example() // nothing is set up
	if o := askSDN(t, pve, 200); len(o.Zones) != 0 || len(o.Networks) != 0 || o.Missing != nil || len(pve.sdnAsked) != 0 {
		t.Errorf("without any = %+v, asked for %q", o, pve.sdnAsked)
	}
	var vnets []string
	for i := range maxVnetsWithSubnets + 5 {
		vnets = append(vnets, fmt.Sprintf(`{"vnet":"v%d","zone":"a"}`, i))
	}
	pve.sdnVnets = "[" + strings.Join(vnets, ",") + "]"
	if o := askSDN(t, pve, 200); len(o.Networks) != maxVnetsWithSubnets+5 || len(pve.sdnAsked) != maxVnetsWithSubnets || len(o.Missing) != 1 {
		t.Errorf("asked %d times, missing %q", len(pve.sdnAsked), o.Missing)
	}
}

func TestDHCPRanges(t *testing.T) {
	for in, want := range map[string]string{
		`[{"start-address":"1","end-address":"2"},{"end-address":"4","start-address":"3"}]`: "1 to 2, 3 to 4",
		"start-address=1,end-address=2,end-address=4,start-address=3":                       "1 to 2, 3 to 4",
		`["start-address=1,end-address=2"]`:                                                 "1 to 2",
		"start-address=1":                                                                   "start-address=1",
		"end-address=2":                                                                     "end-address=2",
		"something else":                                                                    "something else",
	} {
		if got := readable("dhcp-range", in); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
	if got := readable("mtu", "[]"); got != "[]" {
		t.Errorf("another setting = %q", got)
	}
}
