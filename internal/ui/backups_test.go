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

func TestIsRunOf(t *testing.T) {
	const start = "INFO: starting new backup job: vzdump "
	two := proxmox.BackupJob{VMIDs: "102,101", Storage: "nas"}
	all := proxmox.BackupJob{All: 1, Exclude: "7,8", Storage: "nas"}
	pool := proxmox.BackupJob{Pool: "web", Storage: "nas"}
	for _, c := range []struct {
		command string
		job     proxmox.BackupJob
		want    bool
	}{
		{"101 102 --storage nas --quiet 1", two, true},
		{"102 101 --notes-template '{{guestname}} 5' --quiet 1 --storage nas", two, true},
		{"101 102 --storage 'nas'", two, true},
		{"101 --storage nas", two, false},
		{"101 102 103 --storage nas", two, false},
		{"101 102 --storage other", two, false},
		{"--all 1 --exclude 8,7 --storage nas", all, true},
		{"--all 1 --storage nas", all, false},
		{"--storage nas --all 1 --exclude 7,8", two, false},
		{"--all 1 --storage nas", proxmox.BackupJob{Storage: "nas"}, false},
		{"--storage nas", proxmox.BackupJob{All: 1, Storage: "nas"}, false},
		{"--pool web --storage nas", pool, true},
		{"--pool db --storage nas", pool, false},
		{"--storage nas", pool, false},
		{"--storage nas --exclude", proxmox.BackupJob{Storage: "nas"}, true},
	} {
		if got := isRunOf(start+c.command, c.job); got != c.want {
			t.Errorf("%q of %+v = %v", c.command, c.job, got)
		}
	}
	if isRunOf("something else 101 102 --storage nas", two) {
		t.Error("a line that isn't a command matched")
	}
}

func TestBackupJobState(t *testing.T) {
	const command = "INFO: starting new backup job: vzdump 1 2 --storage nas"
	run := func(start, end proxmox.Int, status string, errs ...string) backupRun {
		return backupRun{Task: proxmox.Task{Start: start, End: end, Status: status}, command: command, errors: errs}
	}
	const day = 86400
	off := proxmox.Int(0)
	for name, c := range map[string]struct {
		runs    []backupRun
		enabled *proxmox.Int
		state   State
		reasons []string
		last    int64
	}{
		"never ran":                  {nil, nil, Unknown, nil, 0},
		"worked":                     {[]backupRun{run(day, day+9, "OK")}, nil, Healthy, nil, day},
		"failed before, works again": {[]backupRun{run(day, day+9, "OK"), run(5, 9, "job errors", "x")}, nil, Healthy, nil, day},
		"worked before":              {[]backupRun{run(5, 9, "OK"), run(day, day+9, "job errors", "x")}, nil, Failed, []string{"x"}, day},
		"failed on one node":         {[]backupRun{run(day, day+9, "job errors", "x", "y"), run(day+60, day+99, "OK")}, nil, Failed, []string{"x", "y"}, day + 60},
		"the same on each node":      {[]backupRun{run(day, day+9, "job errors", "x"), run(day+1, day+9, "job errors", "x")}, nil, Failed, []string{"x"}, day + 1},
		"runs on one node":           {[]backupRun{run(day, 0, ""), run(day, day+9, "OK")}, nil, Busy, nil, day},
		"warnings":                   {[]backupRun{run(day, day+9, "OK"), run(day, day+9, "WARNINGS: 1", "w")}, nil, Warning, []string{"w"}, day},
		"turned off":                 {[]backupRun{run(day, day+9, "job errors", "x")}, &off, Stopped, nil, day},
	} {
		j := buildBackups([]proxmox.BackupJob{{ID: "a", VMIDs: "1,2", Storage: "nas", Enabled: c.enabled, NextRun: 7}}, nil, c.runs, nil).Jobs[0]
		if j.State != c.state || !slices.Equal(j.Reasons, c.reasons) || j.Last != c.last || (j.Next == 0) != (c.state == Stopped) {
			t.Errorf("%s: %+v, want %s %q %d", name, j, c.state, c.reasons, c.last)
		}
	}
}

func TestBackupsOrderAndGuests(t *testing.T) {
	off := proxmox.Int(0)
	m := &Map{Nodes: []Node{{Guests: []Guest{{ID: 1, Name: "ours", Operator: true}, {ID: 2, Name: "db", Kind: "container"}}}}}
	b := buildBackups([]proxmox.BackupJob{{ID: "off", Enabled: &off, NextRun: 1}, {ID: "late", NextRun: 9}, {ID: "soon", NextRun: 3}},
		[]proxmox.GuestRef{{VMID: 5, Name: "hidden", Type: "lxc"}, {VMID: 1, Name: "ours"}, {VMID: 2, Name: "db", Type: "lxc"}}, nil, m)
	if b.Jobs[0].ID != "soon" || b.Jobs[1].ID != "late" || b.Jobs[2].ID != "off" {
		t.Errorf("jobs = %+v", b.Jobs)
	}
	if w := b.Without; len(w) != 2 || w[0].Name != "db" || w[1].Name != "hidden" || w[1].Kind != "container" {
		t.Errorf("without = %+v, want those that aren't the operator's", w)
	}
}

func TestBackupsAPI(t *testing.T) {
	pve := example() // pve1 is online, pve2 isn't
	const command = "INFO: starting new backup job: vzdump 9 --storage nas"
	pve.jobs = []proxmox.BackupJob{{ID: "a", VMIDs: "9", Storage: "nas"}}
	pve.backupTasks = map[string][]proxmox.Task{"pve1": {{UPID: "runs", Start: 100}, {UPID: "bad", Start: 90, End: 95, Status: "job errors"}, {UPID: "nolog", Start: 1, End: 2, Status: "OK"}}, "pve2": {{UPID: "away"}}}
	pve.logs = map[string][]string{"runs": {command}, "bad": {command, "INFO: x", "ERROR: Backup of VM 9 failed - unable to find VM '9'", "TASK ERROR: job errors"}, "nolog": {}, "away": {command}}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ask := func(code int) (b Backups) {
		t.Helper()
		w := get(s.Handler(), "localhost", "/api/backups")
		if w.Code != code || strings.Contains(w.Body.String(), "192.0.2.10") {
			t.Fatalf("= %d %s, want %d", w.Code, w.Body.String(), code)
		}
		if code == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
				t.Fatal(err)
			}
		}
		return b
	}
	if j := ask(200).Jobs[0]; j.State != Failed || !slices.Equal(j.Reasons, []string{"Backup of VM 9 failed - unable to find VM '9'"}) || j.Last != 100 {
		t.Errorf("job = %+v", j)
	}
	ask(200)
	if want := []string{"pve1 runs", "pve1 bad", "pve1 nolog"}; !slices.Equal(pve.logAsked, want) {
		t.Errorf("asked for the logs of %q, want %q", pve.logAsked, want)
	}
	// The log of a run that has ended isn't read again, that of the others is.
	pve.logAsked = nil
	now = now.Add(backupsRefresh)
	ask(200)
	if want := []string{"pve1 runs", "pve1 nolog"}; !slices.Equal(pve.logAsked, want) {
		t.Errorf("then asked for the logs of %q, want %q", pve.logAsked, want)
	}
	now = now.Add(backupsRefresh)
	pve.jobsErr = &proxmox.APIError{StatusCode: http.StatusForbidden}
	ask(http.StatusForbidden)
	now = now.Add(retryAfter)
	pve.jobsErr = errors.New("dial 192.0.2.10")
	ask(http.StatusBadGateway)
}

func TestBackupRunErrors(t *testing.T) {
	many := []string{"INFO: first"}
	for range maxBackupErrors + 3 {
		many = append(many, "ERROR: x")
	}
	pve := &fakePVE{logs: map[string][]string{"a": {"INFO: first"}, "many": many}}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	if r, ok := s.backupRun(t.Context(), "pve1", proxmox.Task{UPID: "a", End: 1, Status: "interrupted by signal"}); !ok || !slices.Equal(r.errors, []string{"interrupted by signal"}) {
		t.Errorf("run = %+v, %v", r, ok)
	}
	if r, ok := s.backupRun(t.Context(), "pve1", proxmox.Task{UPID: "many", End: 1, Status: "job errors"}); !ok || len(r.errors) != maxBackupErrors {
		t.Errorf("run = %+v, %v, want %d errors", r, ok, maxBackupErrors)
	}
}
