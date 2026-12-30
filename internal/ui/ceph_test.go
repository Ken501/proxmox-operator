package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func cephExample(t *testing.T) *fakePVE {
	t.Helper()
	pve := example()
	if err := json.Unmarshal([]byte(`{
		"health": {"status": "HEALTH_WARN", "checks": {
			"OSD_NEARFULL": {"severity": "HEALTH_WARN", "summary": {"message": "1 nearfull osd(s)"}, "detail": [{"message": "osd.2 is near full"}]},
			"OSD_DOWN": {"severity": "HEALTH_ERR", "summary": {"message": "1 osds down"}},
			"A_MUTED": {"severity": "HEALTH_ERR", "summary": {"message": "known"}, "muted": true}}},
		"monmap": {"mons": [{"name": "pve1"}, {"name": "pve2"}]}, "quorum_names": ["pve2", "pve1"],
		"pgmap": {"bytes_used": 30, "bytes_total": 100, "write_bytes_sec": 7, "pgs_by_state": [{"state_name": "a-rare-state", "count": 1}, {"state_name": "active+clean", "count": 32}]}}`), &pve.ceph); err != nil {
		t.Fatal(err)
	}
	osd := func(n int, status string, in proxmox.Int, used proxmox.Float) proxmox.CephOSD {
		return proxmox.CephOSD{Name: fmt.Sprintf("osd.%d", n), Host: "pve1", Status: status, In: in, PercentUsed: used, TotalSpace: 100}
	}
	pve.osds = []proxmox.CephOSD{osd(10, "up", 1, 20), osd(0, "up", 1, 84.9), osd(1, "down", 1, 20), osd(2, "up", 1, 85), osd(3, "up", 1, 95), osd(4, "up", 0, 0), osd(5, "down", 0, 0)}
	pve.pools = []proxmox.CephPool{{Name: "vms", Type: "replicated", Size: 3, MinSize: 2, BytesUsed: 9, PercentUsed: 0.25}, {Name: ".mgr"}}
	return pve
}

func TestCeph(t *testing.T) {
	pve := cephExample(t)
	s := NewServer(pve, "", nil, nil, logr.Discard())
	c := s.currentCeph(t.Context()).Ceph
	if c == nil || c.State != Warning || c.Reason != "1 osds down; 1 nearfull osd(s)" || c.Usage != (Usage{30, 100}) || c.Write != 7 || c.Missing != "" {
		t.Fatalf("ceph = %+v", c)
	}
	if k := c.Checks; len(k) != 3 || k[0].Name != "OSD_DOWN" || k[0].State != Failed || k[1].Details[0] != "osd.2 is near full" || !k[2].Muted {
		t.Errorf("checks = %+v, want the worst first and the muted one last", k)
	}
	for i, want := range []struct {
		name  string
		state State
	}{{"osd.0", Healthy}, {"osd.1", Failed}, {"osd.2", Warning}, {"osd.3", Failed}, {"osd.4", Stopped}, {"osd.5", Failed}, {"osd.10", Healthy}} {
		if o := c.OSDs[i]; o.Name != want.name || o.State != want.state || o.Up != (i != 1 && i != 5) || (o.Reason == "") != (o.State == Healthy) {
			t.Errorf("OSD %d = %+v, want %+v", i, o, want)
		}
	}
	if p := c.Pools; len(p) != 2 || p[1] != (CephPool{"vms", "replicated", 3, 2, 9, 0.25}) {
		t.Errorf("pools = %+v", p)
	}
	if c.Groups[0] != (CephGroups{"active+clean", 32}) {
		t.Errorf("groups = %+v, want the most first", c.Groups)
	}
	// pve2 is offline.
	if pve.cephNode != "pve1" {
		t.Errorf("asked %s for the OSDs, want a node that is online", pve.cephNode)
	}
}

func TestCephMonitors(t *testing.T) {
	pve := cephExample(t)
	pve.ceph.QuorumNames = []string{"pve2"}
	c := buildCeph(pve.ceph)
	if c.Monitors[0] != (CephMonitor{"pve1", Failed}) || c.Monitors[1] != (CephMonitor{"pve2", Healthy}) {
		t.Errorf("monitors = %+v", c.Monitors)
	}
	m := &Map{Nodes: []Node{{Name: "off", State: Failed}, {Name: "a", State: Healthy}, {Name: "b", State: Healthy}}}
	for want, monitors := range map[string][]string{"b": {"off", "b"}, "a": {"0", "1"}} {
		if got := cephNode(m, monitors); got != want {
			t.Errorf("with monitors %v: %q, want %q", monitors, got, want)
		}
	}
	if got := cephNode(nil, []string{"b"}); got != "" {
		t.Errorf("without a map: %q", got)
	}
}

func TestCephHasManyDetails(t *testing.T) {
	var s proxmox.CephStatus
	check := proxmox.CephCheck{Severity: "HEALTH_WARN"}
	for range maxCephDetails + 5 {
		check.Detail = append(check.Detail, struct {
			Message string `json:"message"`
		}{"pg"})
	}
	s.Health.Checks = map[string]proxmox.CephCheck{"PG_DEGRADED": check}
	if d := buildCeph(s).Checks[0].Details; len(d) != maxCephDetails+1 || d[maxCephDetails] != "and 5 more" {
		t.Errorf("details = %q", d)
	}
}

func TestCephAPI(t *testing.T) {
	pve := cephExample(t)
	s := NewServer(pve, "", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ask := func() (a cephAnswer) {
		t.Helper()
		w := get(s.Handler(), "localhost", "/api/ceph")
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != http.StatusOK || strings.Contains(w.Body.String(), "192.0.2.10") {
			t.Fatalf("= %d %s, %v", w.Code, w.Body.String(), err)
		}
		return a
	}
	// No Ceph is no problem, and neither is a token that may not read it.
	for _, err := range []error{&proxmox.APIError{StatusCode: 500, Message: "binary not installed: /usr/bin/ceph-mon"}, &proxmox.APIError{StatusCode: 500, Message: "pveceph configuration not initialized - missing '/etc/pve/ceph.conf'"},
		&proxmox.APIError{StatusCode: http.StatusForbidden}} {
		pve.cephErr = err
		if a := ask(); a.Ceph != nil || a.Error != "" {
			t.Errorf("%v: %+v", err, a)
		}
		now = now.Add(cephRefresh)
	}
	pve.cephErr = &proxmox.APIError{StatusCode: 500, Message: "got timeout from 192.0.2.10"}
	if a := ask(); a.Ceph != nil || a.Error == "" {
		t.Errorf("a Ceph that doesn't answer: %+v, want it told", a)
	}
	now = now.Add(cephRefresh)
	pve.cephErr, pve.cephCalls = nil, 0
	ask()
	if a := ask(); a.Ceph == nil || a.Error != "" || pve.cephCalls != 1 {
		t.Errorf("Ceph = %+v after %d calls, want 1", a, pve.cephCalls)
	}
	known := now
	// Once there was one, it isn't just gone.
	for _, err := range []error{errors.New("dial 192.0.2.10"), &proxmox.APIError{StatusCode: 500, Message: "binary not installed: /usr/bin/ceph-mon"}} {
		now = now.Add(cephRefresh)
		pve.cephErr = err
		if a := ask(); a.Ceph == nil || a.Error == "" || !a.Updated.Equal(known) {
			t.Errorf("%v: %+v, want the old state and the error", err, a)
		}
	}
	now = now.Add(cephRefresh)
	pve.cephErr, pve.osdErr = nil, errors.New("dial 192.0.2.10")
	if a := ask(); a.Ceph == nil || a.Error != "" || a.Ceph.Missing == "" || len(a.Ceph.Pools) != 2 {
		t.Errorf("without OSDs: %+v", a)
	}
}
