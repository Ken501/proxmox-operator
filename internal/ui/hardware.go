package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// hardwareRefresh is how long an answer about disks and networks is used again. The nodes ask
// each disk for its health, which shouldn't happen all the time.
const hardwareRefresh = 10 * time.Minute

// Percent of an SSD's rated life in use from which it is a warning.
const wornWarning = 90

// Hardware is what a Proxmox node is made of.
type Hardware struct {
	Node string `json:"node"`
	// Disks and Networks are nil when they were never read.
	Disks    []Disk    `json:"disks"`
	Networks []Network `json:"networks"`
	// Missing says why something isn't there.
	Missing string `json:"missing,omitempty"`
}

// Disk is a disk of a node.
type Disk struct {
	Name   string `json:"name"`
	Model  string `json:"model"`
	Kind   string `json:"kind"`
	Size   int64  `json:"size"`
	Use    string `json:"use"`
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Worn is how much of its rated life an SSD has used, in percent. It is nil when the disk
	// doesn't tell, and can be over 100.
	Worn *int `json:"worn"`
}

// Network is a network interface of a node.
type Network struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	State     State    `json:"state"`
	Reason    string   `json:"reason,omitempty"`
	Addresses []string `json:"addresses"`
	Ports     []string `json:"ports"`
	// VLAN is its number on Device, or 0.
	VLAN   int64  `json:"vlan,omitempty"`
	Device string `json:"device,omitempty"`
}

type hardwareCache struct {
	mu   sync.Mutex // held while Proxmox is asked, so that others wait for the same answer
	at   time.Time
	last []Hardware
}

// serveHardware answers apart from the map, because it takes longer.
func (s *Server) serveHardware(w http.ResponseWriter, r *http.Request) {
	h := s.currentHardware(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(h); err != nil {
		s.log.V(1).Info("the page's connection was lost", "cause", err.Error())
	}
}

func (s *Server) currentHardware(ctx context.Context) []Hardware {
	c := &s.hardware
	c.mu.Lock()
	defer c.mu.Unlock()
	keep := hardwareRefresh
	if slices.ContainsFunc(c.last, func(h Hardware) bool { return h.Missing != "" }) || len(c.last) == 0 {
		keep = time.Minute // it may be over soon
	}
	if !c.at.IsZero() && s.now().Sub(c.at) < keep {
		return c.last
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	all := []Hardware{}
	if m := s.current(ctx).Map; m != nil {
		for _, n := range m.Nodes {
			if n.State == Healthy {
				all = append(all, Hardware{Node: n.Name})
			}
		}
	}
	var wg sync.WaitGroup
	for i := range all {
		wg.Go(func() { s.readHardware(ctx, &all[i]) })
	}
	wg.Wait()
	// What was known before is better than nothing, above all when it was a warning.
	for i := range all {
		old := slices.IndexFunc(c.last, func(h Hardware) bool { return h.Node == all[i].Node })
		if old < 0 {
			continue
		}
		if all[i].Disks == nil {
			all[i].Disks = c.last[old].Disks
		}
		if all[i].Networks == nil {
			all[i].Networks = c.last[old].Networks
		}
	}
	c.last, c.at = all, s.now()
	return all
}

func (s *Server) readHardware(ctx context.Context, h *Hardware) {
	var disks []proxmox.Disk
	var networks []proxmox.Interface
	var diskErr, networkErr error
	var wg sync.WaitGroup
	wg.Go(func() { disks, diskErr = s.pve.Disks(ctx, h.Node) })
	wg.Go(func() { networks, networkErr = s.pve.Interfaces(ctx, h.Node) })
	wg.Wait()
	if diskErr == nil {
		h.Disks = buildDisks(disks)
	}
	if networkErr == nil {
		h.Networks = buildNetworks(networks)
	}
	for what, err := range map[string]error{"disks": diskErr, "networks": networkErr} {
		if err != nil && !proxmox.IsStatus(err, http.StatusForbidden) {
			s.log.Error(err, "a node's hardware can't be read", "node", h.Node, "what", what)
		}
	}
	switch {
	case proxmox.IsStatus(diskErr, http.StatusForbidden) || proxmox.IsStatus(networkErr, http.StatusForbidden):
		h.Missing = "the token may not read its disks and networks: it needs Sys.Audit on the node"
	case diskErr != nil || networkErr != nil:
		h.Missing = "its disks or networks can't be read at the moment"
	}
}

func buildDisks(disks []proxmox.Disk) []Disk {
	out := []Disk{}
	for _, d := range disks {
		o := Disk{Name: strings.TrimPrefix(d.Device, "/dev/"), Model: d.Model, Kind: d.Type, Size: int64(d.Size), Use: d.Used, State: Healthy}
		if len(d.OSDs) > 0 {
			o.Use = "Ceph osd." + strings.Join(d.OSDs, ", osd.")
		}
		if d.Wearout.Known {
			worn := 100 - d.Wearout.Left
			// SSDs count down to 0 in a single byte. Past their rated life, some go on with 255.
			if d.Wearout.Left > 100 && d.Wearout.Left < 256 {
				worn += 256
			}
			if worn >= 0 {
				o.Worn = &worn
			}
		}
		switch {
		case !slices.Contains([]string{"PASSED", "OK", "UNKNOWN", ""}, d.Health):
			o.State, o.Reason = Failed, "its check of itself says "+d.Health+": replace it soon"
		case o.Worn != nil && *o.Worn >= 100:
			o.State, o.Reason = Warning, fmt.Sprintf("it is past its rated life: about %d%% is used. It may still work for long, but plan to replace it", *o.Worn)
		case o.Worn != nil && *o.Worn >= wornWarning:
			o.State, o.Reason = Warning, fmt.Sprintf("%d%% of its rated life is used", *o.Worn)
		case d.Health == "UNKNOWN" || d.Health == "":
			o.State = Unknown
		}
		out = append(out, o)
	}
	slices.SortFunc(out, func(a, b Disk) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

func buildNetworks(interfaces []proxmox.Interface) []Network {
	out := []Network{}
	for _, i := range interfaces {
		n := Network{Name: i.Name, Kind: i.Type, State: Stopped, Addresses: []string{}, Ports: strings.Fields(i.BridgePorts + " " + i.BondPorts + " " + i.OVSPorts), VLAN: int64(i.VLAN), Device: i.VLANDevice}
		for _, a := range []string{i.CIDR, i.CIDR6} {
			if a != "" {
				n.Addresses = append(n.Addresses, a)
			}
		}
		switch {
		case i.Active == 1:
			n.State = Healthy
		case i.Autostart == 1:
			n.State, n.Reason = Warning, "it should come up with the node, but it is down"
		}
		out = append(out, n)
	}
	// Those in use first.
	slices.SortFunc(out, func(a, b Network) int {
		down := func(n Network) int {
			if n.State == Stopped {
				return 1
			}
			return 0
		}
		return cmp.Or(cmp.Compare(down(a), down(b)), cmp.Compare(a.Name, b.Name))
	})
	return out
}
