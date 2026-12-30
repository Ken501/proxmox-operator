package ui

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func lrm(node, status string) proxmox.HAEntry {
	return proxmox.HAEntry{Type: "lrm", Node: node, Status: node + " (" + status + ", Wed Dec 30 17:09:42 2026)"}
}

func TestHA(t *testing.T) {
	m := &Map{Nodes: []Node{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}, {Name: "e"}, {Name: "f"}, {Name: "g"}}}
	nodes := []proxmox.HAEntry{{Type: "quorum", Node: "a", Status: "OK"}, {Type: "master", Node: "a", Status: "a (active, now)"},
		lrm("a", "active"), lrm("b", "idle"), lrm("c", "maintenance mode"), lrm("d", "old timestamp - dead?"), lrm("e", "detected time drift!"), lrm("f", "wait_for_agent_lock"),
		{Type: "lrm", Node: "g", Status: "g (unable to read lrm status)"}, lrm("retired", "old timestamp - dead?")}
	// Without a guest, nobody depends on it.
	if a := buildHA(nodes, m); len(a.Nodes) != 0 || len(a.Guests) != 0 {
		t.Errorf("without guests: %+v", a)
	}
	a := buildHA(append(nodes, proxmox.HAEntry{Type: "service", SID: "vm:102", State: "started"}, proxmox.HAEntry{Type: "service", SID: "ct:7", Node: "a", State: "error", Wanted: "started", Group: "g"}), m)
	var got []string
	for _, n := range a.Nodes {
		got = append(got, n.Name+" "+string(n.State))
	}
	if !slices.Equal(got, []string{"c busy", "d failed", "e warning", "g warning"}) {
		t.Errorf("nodes = %q", got)
	}
	if !strings.HasSuffix(a.Nodes[3].Reason, "unable to read lrm status") || !strings.HasSuffix(a.Nodes[2].Reason, "detected time drift!") {
		t.Errorf("nodes = %+v", a.Nodes)
	}
	if g := a.Guests; len(g) != 2 || g[0].Guest != 7 || g[0].State != Failed || g[0].Wanted != "started" || g[0].Group != "g" || g[1].Guest != 102 || g[1].State != Healthy {
		t.Errorf("guests = %+v", g)
	}
}

func TestHAGuestStates(t *testing.T) {
	for is, want := range map[string]State{"started": Healthy, "stopped": Stopped, "disabled": Stopped, "ignored": Stopped, "error": Failed, "fence": Failed, "recovery": Failed, "not found": Failed,
		"freeze": Warning, "starting": Busy, "stopping": Busy, "migrate": Busy, "relocate": Busy, "queued": Busy} {
		g := haGuest(proxmox.HAEntry{SID: "vm:1", State: is})
		if g.State != want || g.Is != is || (g.Reason != "") != (want == Failed || want == Warning) {
			t.Errorf("%s = %+v, want %s", is, g, want)
		}
	}
}

func TestReplication(t *testing.T) {
	for name, c := range map[string]struct {
		job    proxmox.ReplicationJob
		state  State
		reason string
	}{
		"worked":       {proxmox.ReplicationJob{LastSync: 5}, Healthy, ""},
		"never ran":    {proxmox.ReplicationJob{}, Unknown, ""},
		"failed once":  {proxmox.ReplicationJob{LastSync: 5, FailCount: 1, Error: "no space\n"}, Failed, "no space"},
		"failed often": {proxmox.ReplicationJob{FailCount: 4, Error: "no space"}, Failed, "no space (failed 4 times in a row)"},
		"no reason":    {proxmox.ReplicationJob{FailCount: 1}, Failed, "Proxmox doesn't say why"},
		"tries again":  {proxmox.ReplicationJob{FailCount: 1, PID: 7}, Busy, ""},
		"turned off":   {proxmox.ReplicationJob{FailCount: 1, Disable: 1}, Stopped, ""},
	} {
		c.job.NextSync = 9
		if r := replication(c.job, "pve1"); r.State != c.state || r.Reason != c.reason || r.From != "pve1" || r.Schedule != "*/15" || (r.Next == 0) != (c.state == Stopped) {
			t.Errorf("%s = %+v, want %s %q", name, r, c.state, c.reason)
		}
	}
}

func TestAvailabilityAPI(t *testing.T) {
	pve := example() // pve1 is online, pve2 isn't
	pve.ha = []proxmox.HAEntry{{Type: "service", SID: "vm:101", State: "started"}}
	pve.replications = map[string][]proxmox.ReplicationJob{"pve1": {{ID: "9-0", Guest: 9}, {ID: "8-1", Guest: 8}, {ID: "8-0", Guest: 8}}, "pve2": {{ID: "7-0", Guest: 7}}}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ask := func(code int) (a Availability) {
		t.Helper()
		w := get(s.Handler(), "localhost", "/api/availability")
		if w.Code != code || strings.Contains(w.Body.String(), "192.0.2.10") {
			t.Fatalf("= %d %s, want %d", w.Code, w.Body.String(), code)
		}
		if code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
				t.Fatal(err)
			}
		}
		return a
	}
	if a := ask(200); len(a.Guests) != 1 || len(a.Replications) != 3 || a.Replications[0].ID != "8-0" || a.Replications[2].ID != "9-0" || a.Missing != "" {
		t.Errorf("= %+v", a)
	}
	now = now.Add(availabilityRefresh)
	pve.replicationsErr = errors.New("dial 192.0.2.10")
	if a := ask(200); len(a.Guests) != 1 || !strings.Contains(a.Missing, "of pve1 can't") {
		t.Errorf("without the replication jobs: %+v", a)
	}
	now = now.Add(availabilityRefresh)
	pve.haErr = &proxmox.APIError{StatusCode: http.StatusForbidden}
	ask(http.StatusForbidden)
}
