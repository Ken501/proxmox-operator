package ui

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Task is a running or past task of the cluster.
type Task struct {
	ID   string `json:"id"`
	Node string `json:"node"`
	Type string `json:"type"` // what Proxmox calls it, for example qmstart
	// About is what it works on, usually the number of a VM or container.
	About  string `json:"about,omitempty"`
	User   string `json:"user"`
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
	Start  int64  `json:"start"`         // seconds since 1970
	End    int64  `json:"end,omitempty"` // 0 while it runs
}

// TaskLog is the end of a task's log.
type TaskLog struct {
	Lines []string `json:"lines"`
	// Cut is true when there are more lines than these.
	Cut bool `json:"cut"`
}

const (
	maxLogRead  = 5000 // lines that Proxmox is asked for
	maxLogLines = 500  // lines that are passed on
	maxLogLine  = 1000 // bytes of a line
)

func (s *Server) serveTasks(w http.ResponseWriter, r *http.Request) {
	serveKept(s, w, r, &s.tasks, "tasks", Refresh, s.askTasks)
}

func (s *Server) askTasks(ctx context.Context) ([]Task, error) {
	tasks, err := s.pve.Tasks(ctx)
	return buildTasks(tasks), err
}

// serveTaskLog answers /api/tasklog?id=UPID. Only tasks that are in the list can be asked for,
// so nothing from the request gets into a request to Proxmox.
func (s *Server) serveTaskLog(w http.ResponseWriter, r *http.Request) {
	tasks, err := readKept(r.Context(), s, &s.tasks, "tasks", Refresh, s.askTasks)
	if err != nil {
		http.Error(w, "Proxmox can't be read at the moment; see the log of the web page's pod", http.StatusBadGateway)
		return
	}
	i := slices.IndexFunc(tasks, func(t Task) bool { return t.ID == r.URL.Query().Get("id") })
	if i < 0 {
		http.Error(w, "this task isn't among the latest ones", http.StatusNotFound)
		return
	}
	t := tasks[i]
	key, keep := t.ID, 10*time.Minute
	if t.End == 0 { // it goes on
		key, keep = "running "+t.ID, Refresh
	}
	serveKept(s, w, r, &s.taskLogs, key, keep, func(ctx context.Context) (*TaskLog, error) {
		lines, err := s.pve.TaskLog(ctx, t.Node, t.ID, maxLogRead)
		return taskLog(lines), err
	})
}

func buildTasks(tasks []proxmox.Task) []Task {
	out := []Task{}
	for _, t := range tasks {
		o := Task{ID: t.UPID, Node: t.Node, Type: t.Type, About: t.ID, User: t.User, Start: int64(t.Start), End: int64(t.End)}
		if t.TokenID != "" {
			o.User += "!" + t.TokenID
		}
		switch {
		case t.End == 0 && (t.Status == "" || t.Status == "RUNNING"):
			o.State = Busy
		case t.Status == "OK":
			o.State = Healthy
		case strings.HasPrefix(t.Status, "WARNINGS"):
			o.State, o.Reason = Warning, "it ended with warnings; they are in its log"
		default:
			o.State, o.Reason = Failed, cmp.Or(t.Status, "Proxmox doesn't know how it ended")
		}
		out = append(out, o)
	}
	// Those that run first, then the latest.
	slices.SortFunc(out, func(a, b Task) int {
		running := func(t Task) int {
			if t.State == Busy {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(running(a), running(b)), cmp.Compare(b.Start, a.Start), cmp.Compare(a.ID, b.ID))
	})
	return out
}

func taskLog(lines []string) *TaskLog {
	l := &TaskLog{Lines: []string{}, Cut: len(lines) > maxLogLines || len(lines) >= maxLogRead}
	for _, line := range lines[max(0, len(lines)-maxLogLines):] {
		if len(line) > maxLogLine {
			line = strings.ToValidUTF8(line[:maxLogLine], "") + "…"
		}
		l.Lines = append(l.Lines, line)
	}
	return l
}
