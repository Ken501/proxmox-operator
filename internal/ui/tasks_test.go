package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestTasks(t *testing.T) {
	got := buildTasks([]proxmox.Task{
		{UPID: "old", Start: 1, End: 2, Status: "OK", User: "root@pam"},
		{UPID: "failed", Start: 5, End: 6, Status: "clone failed", User: "a@pve", TokenID: "b"},
		{UPID: "runs", Start: 3, Status: "RUNNING"},
		{UPID: "warned", Start: 4, End: 5, Status: "WARNINGS: 2"},
		{UPID: "lost", Start: 2, End: 3},
	})
	want := []struct {
		id     string
		state  State
		reason string
	}{{"runs", Busy, ""}, {"failed", Failed, "clone failed"}, {"warned", Warning, "warnings"}, {"lost", Failed, "doesn't know"}, {"old", Healthy, ""}}
	for i, w := range want {
		if g := got[i]; g.ID != w.id || g.State != w.state || !strings.Contains(g.Reason, w.reason) || (g.Reason == "") != (w.reason == "") {
			t.Errorf("task %d = %+v, want %+v", i, g, w)
		}
	}
	if got[1].User != "a@pve!b" || got[4].User != "root@pam" {
		t.Errorf("users = %q, %q", got[1].User, got[4].User)
	}
}

func TestTaskLog(t *testing.T) {
	var lines []string
	for i := range maxLogLines {
		lines = append(lines, fmt.Sprint(i))
	}
	if l := taskLog(lines); l.Cut || len(l.Lines) != maxLogLines {
		t.Errorf("a log that fits: cut %v, %d lines", l.Cut, len(l.Lines))
	}
	if l := taskLog(append(lines, "TASK ERROR: x")); !l.Cut || len(l.Lines) != maxLogLines || l.Lines[0] != "1" || l.Lines[maxLogLines-1] != "TASK ERROR: x" {
		t.Errorf("a longer log: cut %v, %d lines, want the end of it", l.Cut, len(l.Lines))
	}
	if l := taskLog([]string{strings.Repeat("é", maxLogLine)}); l.Lines[0] != strings.Repeat("é", maxLogLine/2)+"…" {
		t.Errorf("a long line = %q", l.Lines[0])
	}
	if l := taskLog([]string{"a" + strings.Repeat("é", maxLogLine)}); strings.ContainsRune(l.Lines[0], '\uFFFD') || !strings.HasSuffix(l.Lines[0], "é…") {
		t.Errorf("a line that is cut within a letter ends with %q", l.Lines[0][len(l.Lines[0])-6:])
	}
	if l := taskLog(nil); l.Lines == nil || l.Cut {
		t.Errorf("no log = %+v", l)
	}
}

func TestTasksAPI(t *testing.T) {
	const past, running = "UPID:pve1:1:2:3:qmstart:7:root@pam:", "UPID:pve2:1:2:3:vzdump::root@pam:"
	pve := &fakePVE{tasks: []proxmox.Task{{UPID: past, Node: "pve1", End: 2, Status: "OK"}, {UPID: running, Node: "pve2", Start: 1}}, taskLog: []string{"TASK OK"}}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ask := func(path string, code int) string {
		t.Helper()
		w := get(s.Handler(), "localhost", path)
		if w.Code != code || strings.Contains(w.Body.String(), "192.0.2.10") {
			t.Errorf("%s = %d %s, want %d", path, w.Code, w.Body.String(), code)
		}
		return w.Body.String()
	}
	log := func(id string) string { return "/api/tasklog?id=" + url.QueryEscape(id) }
	var ts []Task
	if err := json.Unmarshal([]byte(ask("/api/tasks", 200)), &ts); err != nil || len(ts) != 2 || ts[0].ID != running {
		t.Errorf("tasks = %+v, %v", ts, err)
	}
	if b := ask(log(past), 200); !strings.Contains(b, "TASK OK") {
		t.Errorf("log = %s", b)
	}
	ask(log(running), 200)
	ask(log("UPID:pve1:9:9:9:qmstart:7:root@pam:"), http.StatusNotFound)
	ask("/api/tasklog", http.StatusNotFound)
	// The log of a task that runs gets longer, the other one doesn't.
	now = now.Add(Refresh)
	ask(log(past), 200)
	ask(log(running), 200)
	if want := []string{"pve1 " + past, "pve2 " + running, "pve2 " + running}; !slices.Equal(pve.logAsked, want) {
		t.Errorf("asked %q, want %q", pve.logAsked, want)
	}
	// When it has ended, its log is read once more at once.
	now = now.Add(Refresh)
	ask(log(running), 200)
	pve.tasks[1].End, pve.tasks[1].Status = 9, "OK"
	now = now.Add(Refresh)
	ask(log(running), 200)
	ask(log(running), 200)
	if n := len(pve.logAsked); n != 5 {
		t.Errorf("asked for %d logs, want 5", n)
	}
	now = now.Add(time.Hour)
	pve.logErr = errors.New("dial 192.0.2.10")
	ask(log(past), http.StatusBadGateway)
	now = now.Add(retryAfter)
	pve.logErr = &proxmox.APIError{StatusCode: http.StatusForbidden}
	ask(log(past), http.StatusForbidden)
	now = now.Add(time.Hour)
	pve.tasksErr = errors.New("dial 192.0.2.10")
	ask("/api/tasks", http.StatusBadGateway)
	ask(log(past), http.StatusBadGateway)
}
