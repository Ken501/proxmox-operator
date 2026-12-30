package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

const (
	sdnRefresh = time.Minute
	// Each virtual network takes a request for its subnets.
	maxVnetsWithSubnets = 200
)

// SDN is what Proxmox calls software-defined networks.
type SDN struct {
	Zones    []SDNItem `json:"zones"`
	Networks []SDNItem `json:"networks"`
	// Missing says what isn't there.
	Missing []string `json:"missing,omitempty"`
}

// SDNItem is a zone or a virtual network.
type SDNItem struct {
	Name    string `json:"name"`
	State   State  `json:"state"`
	Reason  string `json:"reason,omitempty"`
	Kind    string `json:"kind,omitempty"`    // of a zone: simple, vlan, vxlan and others
	Zone    string `json:"zone,omitempty"`    // of a network
	Tag     string `json:"tag,omitempty"`     // the VLAN or VXLAN of a network
	Comment string `json:"comment,omitempty"` // the alias of a network
	// Settings are the others, and Changes those that aren't applied yet.
	Settings []Setting `json:"settings"`
	Changes  []Setting `json:"changes,omitempty"`
	Subnets  []Subnet  `json:"subnets,omitempty"`
}

// Setting is a setting with Proxmox's name for it.
type Setting struct {
	Name string `json:"name"`
	Was  string `json:"was,omitempty"` // for changes
	Is   string `json:"is"`            // empty when it is removed
}

// Subnet is a range of addresses in a virtual network.
type Subnet struct {
	CIDR     string    `json:"cidr"`
	State    State     `json:"state"`
	Reason   string    `json:"reason,omitempty"`
	Settings []Setting `json:"settings"`
	Changes  []Setting `json:"changes,omitempty"`
}

func (s *Server) serveSDN(w http.ResponseWriter, r *http.Request) {
	m := s.current(r.Context()).Map
	serveKept(s, w, r, &s.sdn, "sdn", sdnRefresh, func(ctx context.Context) (*SDN, error) { return s.readSDN(ctx, m) })
}

func (s *Server) readSDN(ctx context.Context, m *Map) (*SDN, error) {
	zones, err := s.pve.SDNZones(ctx)
	if err != nil {
		return nil, err
	}
	vnets, err := s.pve.SDNVnets(ctx)
	if err != nil {
		return nil, err
	}
	o := &SDN{Zones: []SDNItem{}, Networks: []SDNItem{}}
	for _, z := range zones {
		o.Zones = append(o.Zones, sdnItem(z, "zone"))
	}
	withoutSubnets := false
	for i, v := range vnets {
		n := sdnItem(v, "vnet")
		if v.State != "deleted" && i < maxVnetsWithSubnets {
			subnets, err := s.pve.SDNSubnets(ctx, n.Name)
			if err != nil {
				s.log.Error(err, "the subnets of a virtual network can't be read", "vnet", n.Name)
				withoutSubnets = true
			}
			for _, sub := range subnets {
				n.Subnets = append(n.Subnets, subnet(sub))
			}
			if n.State == Healthy && slices.ContainsFunc(n.Subnets, func(s Subnet) bool { return s.State == Warning }) {
				n.State, n.Reason = Warning, "changes of its subnets aren't applied yet"
			}
		}
		o.Networks = append(o.Networks, n)
	}
	if withoutSubnets {
		o.Missing = append(o.Missing, "the subnets of some networks can't be read at the moment")
	}
	if len(vnets) > maxVnetsWithSubnets {
		o.Missing = append(o.Missing, "only the subnets of the first 200 networks are read")
	}
	if m != nil && len(zones) > 0 {
		s.addSDNStatus(ctx, o, m)
	}
	return o, nil
}

// addSDNStatus adds how the zones and networks are on the nodes that are online.
func (s *Server) addSDNStatus(ctx context.Context, o *SDN, m *Map) {
	seen := map[string]bool{}
	waiting, failed, networks := map[string][]string{}, map[string][]string{}, map[string][]string{} // by zone, zone and network
	var unread []string
	for _, n := range m.Nodes {
		if n.State != Healthy {
			continue
		}
		zones, err := s.pve.SDNZoneStatus(ctx, n.Name)
		if err != nil {
			s.log.Error(err, "the state of a node's virtual networks can't be read", "node", n.Name)
			unread = append(unread, n.Name)
			continue
		}
		for _, z := range zones {
			seen[z.Zone] = true
			switch z.Status {
			case "pending":
				waiting[z.Zone] = append(waiting[z.Zone], n.Name)
			case "error":
				failed[z.Zone] = append(failed[z.Zone], n.Name)
				vnets, err := s.pve.SDNVnetStatus(ctx, n.Name, z.Zone)
				if err != nil {
					s.log.Error(err, "the state of a zone's virtual networks can't be read", "node", n.Name, "zone", z.Zone)
				}
				for _, v := range vnets {
					if v.Status == "error" {
						networks[v.Vnet] = append(networks[v.Vnet], "on "+n.Name+": "+cmp.Or(strings.TrimSpace(v.Message), "Proxmox doesn't say why"))
					}
				}
			}
		}
	}
	if len(unread) > 0 {
		o.Missing = append(o.Missing, "the state on "+strings.Join(unread, ", ")+" can't be read at the moment")
	}
	for i := range o.Zones {
		z := &o.Zones[i]
		switch {
		case failed[z.Name] != nil:
			z.State, z.Reason = Failed, "it has networks that don't work on "+strings.Join(failed[z.Name], ", ")
		case z.State != Healthy: // its changes aren't applied yet
		case waiting[z.Name] != nil:
			z.State, z.Reason = Warning, "the latest configuration isn't applied on "+strings.Join(waiting[z.Name], ", ")
		case !seen[z.Name]:
			z.State, z.Reason = Unknown, "no node says how it is"
		}
	}
	for i := range o.Networks {
		if errs := networks[o.Networks[i].Name]; errs != nil {
			o.Networks[i].State, o.Networks[i].Reason = Failed, strings.Join(errs, "; ")
		}
	}
}

func sdnItem(o proxmox.SDNObject, id string) SDNItem {
	i := SDNItem{Name: o.Values[id]}
	value := func(key string) string { return cmp.Or(o.Values[key], o.Pending[key]) } // new ones have it only there
	i.State, i.Reason = applied(o.State)
	if id == "zone" {
		i.Kind = value("type")
		i.Settings, i.Changes = settings(o, "zone", "type")
		return i
	}
	i.Zone, i.Tag, i.Comment = value("zone"), value("tag"), value("alias")
	i.Settings, i.Changes = settings(o, "vnet", "type", "zone", "tag", "alias")
	return i
}

func subnet(o proxmox.SDNObject) Subnet {
	n := Subnet{CIDR: o.Values["cidr"]}
	n.State, n.Reason = applied(o.State)
	n.Settings, n.Changes = settings(o, "cidr", "id", "subnet", "network", "mask", "zone", "vnet", "type")
	return n
}

// applied says what it means that a change isn't applied.
func applied(state string) (State, string) {
	switch state {
	case "":
		return Healthy, ""
	case "new":
		return Warning, "it is new and isn't applied yet"
	case "deleted":
		return Warning, "it is deleted, but that isn't applied yet"
	}
	return Warning, "changes of it aren't applied yet"
}

// settings returns the settings in use and those that will change. For a new object, which has
// none in use, the first are what it will have. Those that are shown elsewhere are left out of
// the first.
func settings(o proxmox.SDNObject, shown ...string) (now, changes []Setting) {
	now = []Setting{}
	values, pending := o.Values, o.Pending
	if o.State == "new" {
		values, pending = o.Pending, nil
	}
	for _, k := range slices.Sorted(maps.Keys(values)) {
		// Lists without anything in them are sent as well.
		if v := values[k]; k != "digest" && !slices.Contains(shown, k) && v != "" && v != "[]" && v != "null" {
			now = append(now, Setting{Name: k, Is: readable(k, v)})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(pending)) {
		is := pending[k]
		if is == "deleted" {
			is = ""
		}
		changes = append(changes, Setting{Name: k, Was: readable(k, o.Values[k]), Is: readable(k, is)})
	}
	return now, changes
}

// readable returns the value of a setting. Proxmox sends ranges of DHCP addresses as a list of
// objects when they are in use, and as text when they are pending.
func readable(name, v string) string {
	if name != "dhcp-range" || v == "" {
		return v
	}
	var ranges []map[string]string
	if json.Unmarshal([]byte(v), &ranges) != nil {
		var texts []string
		if json.Unmarshal([]byte(v), &texts) != nil {
			texts = []string{v}
		}
		ranges = nil // it may have some already
		// For example start-address=192.0.2.5,end-address=192.0.2.9, and the next one after a comma.
		for _, part := range strings.Split(strings.Join(texts, ","), ",") {
			k, address, _ := strings.Cut(part, "=")
			if n := len(ranges); n == 0 || ranges[n-1][k] != "" {
				ranges = append(ranges, map[string]string{})
			}
			ranges[len(ranges)-1][k] = address
		}
	}
	var out []string
	for _, r := range ranges {
		if r["start-address"] == "" || r["end-address"] == "" {
			return v
		}
		out = append(out, r["start-address"]+" to "+r["end-address"])
	}
	return cmp.Or(strings.Join(out, ", "), v)
}
