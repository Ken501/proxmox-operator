package ui

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

const availabilityRefresh = 15 * time.Second

// Availability is what Proxmox does to keep guests available.
type Availability struct {
	// Guests are managed by Proxmox HA.
	Guests []HAGuest `json:"guests"`
	// Nodes are those whose HA service has a problem. It only matters when there are guests.
	Nodes        []HANode      `json:"nodes"`
	Replications []Replication `json:"replications"`
	// Missing says why something isn't there.
	Missing string `json:"missing,omitempty"`
}

// HAGuest is a VM or container that Proxmox HA manages.
type HAGuest struct {
	Guest   int64  `json:"guest"`
	Node    string `json:"node"`
	State   State  `json:"state"`
	Is      string `json:"is"`     // what Proxmox calls the state
	Wanted  string `json:"wanted"` // the state someone asked for
	Group   string `json:"group,omitempty"`
	Comment string `json:"comment,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// HANode is a node whose HA service has a problem.
type HANode struct {
	Name   string `json:"name"`
	State  State  `json:"state"`
	Reason string `json:"reason"`
}

// Replication copies a guest's disks to another node.
type Replication struct {
	ID       string `json:"id"`
	Guest    int64  `json:"guest"`
	From     string `json:"from"`
	To       string `json:"to"`
	Schedule string `json:"schedule"`
	Comment  string `json:"comment,omitempty"`
	State    State  `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Last     int64  `json:"last,omitempty"` // the last run that worked, in seconds since 1970
	Next     int64  `json:"next,omitempty"`
}

func (s *Server) serveAvailability(w http.ResponseWriter, r *http.Request) {
	m := s.current(r.Context()).Map
	serveKept(s, w, r, &s.availability, "availability", availabilityRefresh, func(ctx context.Context) (*Availability, error) {
		entries, err := s.pve.HAStatus(ctx)
		if err != nil {
			return nil, err
		}
		a := buildHA(entries, m)
		if m == nil {
			return a, nil
		}
		var failed []string
		for _, n := range m.Nodes {
			if n.State != Healthy {
				continue
			}
			jobs, err := s.pve.ReplicationJobs(ctx, n.Name)
			if err != nil {
				s.log.Error(err, "a node's replication jobs can't be read", "node", n.Name)
				failed = append(failed, n.Name)
				continue
			}
			for _, j := range jobs {
				a.Replications = append(a.Replications, replication(j, n.Name))
			}
		}
		if len(failed) > 0 {
			a.Missing = "the replication jobs of " + strings.Join(failed, ", ") + " can't be read at the moment"
		}
		slices.SortFunc(a.Replications, func(a, b Replication) int { return cmp.Or(cmp.Compare(a.Guest, b.Guest), cmp.Compare(a.ID, b.ID)) })
		return a, nil
	})
}

func buildHA(entries []proxmox.HAEntry, m *Map) *Availability {
	a := &Availability{Guests: []HAGuest{}, Nodes: []HANode{}, Replications: []Replication{}}
	for _, e := range entries {
		if e.Type == "service" {
			a.Guests = append(a.Guests, haGuest(e))
		}
	}
	slices.SortFunc(a.Guests, func(a, b HAGuest) int { return cmp.Compare(a.Guest, b.Guest) })
	if len(a.Guests) == 0 || m == nil {
		return a
	}
	for _, e := range entries {
		// Proxmox HA remembers nodes that have left the cluster long ago.
		if e.Type != "lrm" || !slices.ContainsFunc(m.Nodes, func(n Node) bool { return n.Name == e.Node }) {
			continue
		}
		_, status, _ := strings.Cut(e.Status, " (")
		status, _, _ = strings.Cut(strings.TrimSuffix(status, ")"), ", ")
		switch {
		case status == "active" || status == "idle" || status == "wait_for_agent_lock":
		case strings.HasSuffix(status, " mode"): // maintenance, restart
			a.Nodes = append(a.Nodes, HANode{e.Node, Busy, "its HA service is in " + status})
		case strings.HasPrefix(status, "old timestamp"):
			a.Nodes = append(a.Nodes, HANode{e.Node, Failed, "its HA service hasn't reported for more than 30 seconds"})
		default:
			a.Nodes = append(a.Nodes, HANode{e.Node, Warning, "its HA service reports: " + cmp.Or(status, "nothing")})
		}
	}
	return a
}

func haGuest(e proxmox.HAEntry) HAGuest {
	_, id, _ := strings.Cut(e.SID, ":")
	n, _ := strconv.ParseInt(id, 10, 64) // 0 is shown as an unknown guest
	g := HAGuest{Guest: n, Node: e.Node, Is: e.State, Wanted: e.Wanted, Group: e.Group, Comment: e.Comment, State: Busy}
	switch e.State {
	case "started":
		g.State = Healthy
	case "stopped", "disabled", "ignored":
		g.State = Stopped
	case "error":
		g.State, g.Reason = Failed, "Proxmox HA gave up on it. After solving the problem, set its state to disabled and then to started again"
	case "fence":
		g.State, g.Reason = Failed, "its node is being shut out of the cluster, so that it can start on another one"
	case "recovery":
		g.State, g.Reason = Failed, "its node failed, and Proxmox HA looks for another one"
	case "not found":
		g.State, g.Reason = Failed, "Proxmox HA manages it, but it doesn't exist"
	case "freeze":
		g.State, g.Reason = Warning, "Proxmox HA leaves it alone while its node restarts"
	}
	return g
}

func replication(j proxmox.ReplicationJob, node string) Replication {
	r := Replication{ID: j.ID, Guest: int64(j.Guest), From: node, To: j.Target, Schedule: cmp.Or(j.Schedule, "*/15"), Comment: j.Comment, Last: int64(j.LastSync), Next: int64(j.NextSync), State: Healthy}
	switch {
	case j.Disable == 1:
		r.State, r.Next = Stopped, 0
	case j.PID != 0:
		r.State = Busy
	case j.FailCount > 0:
		r.State, r.Reason = Failed, cmp.Or(strings.TrimSpace(j.Error), "Proxmox doesn't say why")
		if j.FailCount > 1 {
			r.Reason += " (failed " + strconv.FormatInt(int64(j.FailCount), 10) + " times in a row)"
		}
	case j.LastSync == 0:
		r.State = Unknown
	}
	return r
}
