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

// cephRefresh is how long an answer about Ceph is used again.
const cephRefresh = 30 * time.Second

// Ceph is the state of the Ceph cluster on the Proxmox nodes.
type Ceph struct {
	State  State       `json:"state"`
	Reason string      `json:"reason,omitempty"`
	Checks []CephCheck `json:"checks"`
	Usage  Usage       `json:"usage"` // in bytes, with all copies
	// Monitors has the name of each, with whether it takes part.
	Monitors []CephMonitor `json:"monitors"`
	OSDs     []CephOSD     `json:"osds"`
	Pools    []CephPool    `json:"pools"`
	// Groups are how many placement groups are in which state.
	Groups []CephGroups `json:"groups"`
	// These are in bytes per second.
	Read     float64 `json:"read"`
	Write    float64 `json:"write"`
	Recovery float64 `json:"recovery"`
	// Missing says why OSDs and Pools aren't there.
	Missing string `json:"missing,omitempty"`
}

// CephCheck is something that is wrong.
type CephCheck struct {
	Name    string   `json:"name"`
	State   State    `json:"state"`
	Message string   `json:"message"`
	Details []string `json:"details"`
	Muted   bool     `json:"muted"`
}

// CephMonitor is a monitor of Ceph.
type CephMonitor struct {
	Name  string `json:"name"`
	State State  `json:"state"`
}

// CephOSD is a disk of Ceph.
type CephOSD struct {
	Name string `json:"name"`
	// Up is true when it runs and Ceph reaches it.
	Up        bool    `json:"up"`
	Node      string  `json:"node"`
	Kind      string  `json:"kind"`
	State     State   `json:"state"`
	Reason    string  `json:"reason,omitempty"`
	Usage     Usage   `json:"usage"`
	LatencyMS float64 `json:"latencyMs"`
}

// CephPool is a pool of Ceph.
type CephPool struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Copies is how many there are of everything, Needed how many must be there. For erasure
	// coding they are parts instead.
	Copies int64   `json:"copies"`
	Needed int64   `json:"needed"`
	Used   int64   `json:"used"`  // bytes, with all copies
	Share  float64 `json:"share"` // of the space it can have, from 0 to 1
}

// CephGroups are placement groups in the same state.
type CephGroups struct {
	State string `json:"state"`
	Count int64  `json:"count"`
}

// maxCephDetails is how many details of a check are passed on. With many disks there can be
// thousands.
const maxCephDetails = 20

type cephAnswer struct {
	// Ceph is nil when the cluster has none, or the token may not read it.
	Ceph    *Ceph     `json:"ceph"`
	Updated time.Time `json:"updated"`
	Error   string    `json:"error,omitempty"`
}

type cephCache struct {
	mu   sync.Mutex // held while Proxmox is asked, so that others wait for the same answer
	at   time.Time
	last cephAnswer
}

// serveCeph answers apart from the map, because Proxmox can take long to answer when Ceph has
// a problem.
func (s *Server) serveCeph(w http.ResponseWriter, r *http.Request) {
	a := s.currentCeph(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(a); err != nil {
		s.log.V(1).Info("the page's connection was lost", "cause", err.Error())
	}
}

func (s *Server) currentCeph(ctx context.Context) cephAnswer {
	c := &s.ceph
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() && s.now().Sub(c.at) < cephRefresh {
		return c.last
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	ceph, err := readCeph(ctx, s.pve, s.current(ctx).Map)
	c.at = s.now()
	switch {
	case err == nil:
		if c.last.Error != "" {
			s.log.Info("Ceph can be read again")
		}
		c.last = cephAnswer{Ceph: ceph, Updated: c.at}
	case c.last.Ceph == nil && (proxmox.IsNoCeph(err) || proxmox.IsStatus(err, http.StatusForbidden)):
		c.last = cephAnswer{Updated: c.at}
	default:
		if c.last.Error == "" {
			s.log.Error(err, "Ceph's state can't be read")
		}
		// The details are for the log.
		c.last.Error = "Ceph's state can't be read at the moment; see the log of the web page's pod"
	}
	return c.last
}

// readCeph asks Proxmox about Ceph. m has the nodes that can be asked; it may be nil.
func readCeph(ctx context.Context, pve Reader, m *Map) (*Ceph, error) {
	status, err := pve.CephStatus(ctx)
	if err != nil {
		return nil, err
	}
	c := buildCeph(status)
	node := cephNode(m, status.QuorumNames)
	if node == "" {
		c.Missing = "no Proxmox node is online that could be asked for the OSDs and pools"
		return c, nil
	}
	var osds []proxmox.CephOSD
	var pools []proxmox.CephPool
	var osdErr, poolErr error
	var wg sync.WaitGroup
	wg.Go(func() { osds, osdErr = pve.CephOSDs(ctx, node) })
	wg.Go(func() { pools, poolErr = pve.CephPools(ctx, node) })
	wg.Wait()
	if osdErr != nil || poolErr != nil {
		c.Missing = "the OSDs or pools can't be read at the moment"
	}
	c.addOSDs(osds)
	c.addPools(pools)
	return c, nil
}

// cephNode returns a node to ask. One with a monitor has Ceph for sure; usually a monitor has
// its node's name.
func cephNode(m *Map, monitors []string) string {
	other := ""
	if m != nil {
		for _, n := range m.Nodes {
			switch {
			case n.State != Healthy:
			case slices.Contains(monitors, n.Name):
				return n.Name
			case other == "":
				other = n.Name
			}
		}
	}
	return other
}

func cephState(health string) State {
	switch health {
	case "HEALTH_OK":
		return Healthy
	case "HEALTH_WARN":
		return Warning
	case "HEALTH_ERR":
		return Failed
	}
	return Unknown
}

func buildCeph(s proxmox.CephStatus) *Ceph {
	c := &Ceph{State: cephState(s.Health.Status), Checks: []CephCheck{}, Monitors: []CephMonitor{}, OSDs: []CephOSD{}, Pools: []CephPool{}, Groups: []CephGroups{},
		Usage: Usage{float64(s.PGMap.BytesUsed), float64(s.PGMap.BytesTotal)},
		Read:  float64(s.PGMap.ReadBytes), Write: float64(s.PGMap.WriteBytes), Recovery: float64(s.PGMap.RecoveryBytes)}
	for name, check := range s.Health.Checks {
		out := CephCheck{Name: name, State: cephState(check.Severity), Message: check.Summary.Message, Details: []string{}, Muted: check.Muted}
		for i, d := range check.Detail {
			if i == maxCephDetails {
				out.Details = append(out.Details, fmt.Sprintf("and %d more", len(check.Detail)-i))
				break
			}
			out.Details = append(out.Details, d.Message)
		}
		c.Checks = append(c.Checks, out)
	}
	// The worst first, and muted ones last.
	rank := func(k CephCheck) int {
		switch {
		case k.Muted:
			return 2
		case k.State == Failed:
			return 0
		}
		return 1
	}
	slices.SortFunc(c.Checks, func(a, b CephCheck) int { return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Name, b.Name)) })
	var reasons []string
	for _, k := range c.Checks {
		if !k.Muted {
			reasons = append(reasons, k.Message)
		}
	}
	c.Reason = strings.Join(reasons, "; ")
	for _, m := range s.MonMap.Mons {
		state := Failed
		if slices.Contains(s.QuorumNames, m.Name) {
			state = Healthy
		}
		c.Monitors = append(c.Monitors, CephMonitor{m.Name, state})
	}
	for _, g := range s.PGMap.States {
		c.Groups = append(c.Groups, CephGroups{g.Name, int64(g.Count)})
	}
	slices.SortFunc(c.Groups, func(a, b CephGroups) int { return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.State, b.State)) })
	return c
}

func (c *Ceph) addOSDs(osds []proxmox.CephOSD) {
	for _, o := range osds {
		out := CephOSD{Name: o.Name, Up: o.Status == "up", Node: o.Host, Kind: o.DeviceClass, State: Healthy, Usage: Usage{float64(o.BytesUsed), float64(o.TotalSpace)}, LatencyMS: float64(o.ApplyLatency)}
		switch {
		case !out.Up:
			out.State, out.Reason = Failed, "Ceph doesn't reach it"
		case o.In == 0:
			out.State, out.Reason = Stopped, "it runs, but Ceph keeps no data on it"
		case o.PercentUsed >= storageFull*100:
			out.State, out.Reason = Failed, "it is almost full; Ceph stops all writing when a disk is full"
		case o.PercentUsed >= storageWarning*100:
			out.State, out.Reason = Warning, "it is filling up"
		}
		c.OSDs = append(c.OSDs, out)
	}
	// By number, not osd.10 before osd.2.
	slices.SortFunc(c.OSDs, func(a, b CephOSD) int {
		return cmp.Or(cmp.Compare(len(a.Name), len(b.Name)), cmp.Compare(a.Name, b.Name))
	})
}

func (c *Ceph) addPools(pools []proxmox.CephPool) {
	for _, p := range pools {
		c.Pools = append(c.Pools, CephPool{Name: p.Name, Kind: p.Type, Copies: int64(p.Size), Needed: int64(p.MinSize), Used: int64(p.BytesUsed), Share: float64(p.PercentUsed)})
	}
	slices.SortFunc(c.Pools, func(a, b CephPool) int { return cmp.Compare(a.Name, b.Name) })
}
