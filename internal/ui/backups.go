package ui

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

const (
	backupsRefresh = time.Minute
	// maxBackupRuns is how many runs of a node are looked at to find the last one of each job.
	maxBackupRuns = 30
	// A job starts on all nodes at about the same time.
	sameRun = 10 * time.Minute
	// maxBackupErrors is how many errors of a run are passed on. All are in its log.
	maxBackupErrors = 5
)

// Backups is what is backed up, and how that went.
type Backups struct {
	Jobs []BackupJob `json:"jobs"`
	// Without has the guests that no job covers. The operator's aren't among them: it
	// replaces its VMs instead.
	Without []Guest `json:"without"`
}

// BackupJob is a scheduled backup.
type BackupJob struct {
	ID       string `json:"id"`
	Comment  string `json:"comment,omitempty"`
	Schedule string `json:"schedule"`
	Storage  string `json:"storage"`
	Node     string `json:"node,omitempty"` // empty for all nodes
	// Guests are the numbers of what it backs up. It has none when All or Pool is set.
	Guests  []int64 `json:"guests"`
	All     bool    `json:"all"`
	Exclude []int64 `json:"exclude"`
	Pool    string  `json:"pool,omitempty"`
	Next    int64   `json:"next,omitempty"` // seconds since 1970
	State   State   `json:"state"`
	// Reasons say what went wrong in the last run.
	Reasons []string `json:"reasons"`
	// Last is when the last run started, or 0 when it isn't among the latest tasks.
	Last int64 `json:"last,omitempty"`
}

// backupRun is a run of a job on one node.
type backupRun struct {
	proxmox.Task
	// command is the first line of its log: only that says which job it was.
	command string
	errors  []string
}

// backupLogs has what was read from the logs of runs that have ended. These don't change.
type backupLogs struct {
	mu    sync.Mutex
	known map[string]backupRun
}

func (s *Server) serveBackups(w http.ResponseWriter, r *http.Request) {
	m := s.current(r.Context()).Map
	serveKept(s, w, r, &s.backups, "backups", backupsRefresh, func(ctx context.Context) (*Backups, error) {
		jobs, err := s.pve.BackupJobs(ctx)
		if err != nil {
			return nil, err
		}
		without, err := s.pve.NotBackedUp(ctx)
		if err != nil {
			return nil, err
		}
		var runs []backupRun
		if len(jobs) > 0 {
			runs = s.backupRuns(ctx, m)
		}
		return buildBackups(jobs, without, runs, m), nil
	})
}

// backupRuns returns the latest runs of all nodes. What can't be read is left out: the jobs
// are worth showing without it.
func (s *Server) backupRuns(ctx context.Context, m *Map) []backupRun {
	if m == nil {
		return nil
	}
	found := make([][]backupRun, len(m.Nodes))
	var wg sync.WaitGroup
	for i, n := range m.Nodes {
		if n.State != Healthy {
			continue
		}
		wg.Go(func() {
			tasks, err := s.pve.BackupTasks(ctx, n.Name, maxBackupRuns)
			if err != nil {
				s.log.Error(err, "a node's backup runs can't be read", "node", n.Name)
				return
			}
			for _, t := range tasks {
				if run, ok := s.backupRun(ctx, n.Name, t); ok {
					found[i] = append(found[i], run)
				}
			}
		})
	}
	wg.Wait()
	runs := slices.Concat(found...)
	s.backupLogs.mu.Lock()
	defer s.backupLogs.mu.Unlock()
	s.backupLogs.known = map[string]backupRun{} // older ones aren't asked for again
	for _, r := range runs {
		if r.End != 0 {
			s.backupLogs.known[r.UPID] = r
		}
	}
	return runs
}

func (s *Server) backupRun(ctx context.Context, node string, t proxmox.Task) (backupRun, bool) {
	s.backupLogs.mu.Lock()
	run, ok := s.backupLogs.known[t.UPID]
	s.backupLogs.mu.Unlock()
	if ok {
		return run, true
	}
	limit := 1
	if t.End != 0 && t.Status != "OK" {
		limit = maxLogRead
	}
	lines, err := s.pve.TaskLog(ctx, node, t.UPID, limit)
	if err != nil || len(lines) == 0 {
		return backupRun{}, false
	}
	run = backupRun{Task: t, command: lines[0]}
	for _, l := range lines {
		if e, ok := strings.CutPrefix(l, "ERROR: "); ok && len(run.errors) < maxBackupErrors {
			run.errors = append(run.errors, e[:min(len(e), maxLogLine)])
		}
	}
	if len(run.errors) == 0 && t.End != 0 && t.Status != "OK" {
		run.errors = []string{t.Status}
	}
	return run, true
}

func buildBackups(jobs []proxmox.BackupJob, without []proxmox.GuestRef, runs []backupRun, m *Map) *Backups {
	b := &Backups{Jobs: []BackupJob{}, Without: []Guest{}}
	for _, j := range jobs {
		o := BackupJob{ID: j.ID, Comment: j.Comment, Schedule: j.Schedule, Storage: j.Storage, Node: j.Node, Guests: numbers(j.VMIDs), All: j.All == 1, Exclude: numbers(j.Exclude), Pool: j.Pool, Next: int64(j.NextRun), State: Unknown, Reasons: []string{}}
		var own []backupRun
		for _, r := range runs {
			if isRunOf(r.command, j) {
				own = append(own, r)
				o.Last = max(o.Last, int64(r.Start))
			}
		}
		for _, r := range own {
			if o.Last-int64(r.Start) > int64(sameRun.Seconds()) {
				continue // an older run
			}
			state := Failed
			switch {
			case r.End == 0:
				state = Busy
			case r.Status == "OK":
				state = Healthy
			case strings.HasPrefix(r.Status, "WARNINGS"):
				state = Warning
			}
			// The worst of all nodes; a run that isn't over says more than one that is.
			order := []State{Unknown, Healthy, Busy, Warning, Failed}
			if slices.Index(order, state) > slices.Index(order, o.State) {
				o.State = state
			}
			for _, e := range r.errors {
				if !slices.Contains(o.Reasons, e) { // each node says the same about a guest that is gone
					o.Reasons = append(o.Reasons, e)
				}
			}
		}
		if j.Enabled != nil && *j.Enabled == 0 {
			o.State, o.Reasons, o.Next = Stopped, []string{}, 0
		}
		b.Jobs = append(b.Jobs, o)
	}
	slices.SortFunc(b.Jobs, func(a, b BackupJob) int {
		off := func(j BackupJob) int {
			if j.State == Stopped {
				return 1
			}
			return 0
		}
		return cmp.Or(cmp.Compare(off(a), off(b)), cmp.Compare(a.Next, b.Next), cmp.Compare(a.ID, b.ID))
	})
	guests := map[int64]Guest{}
	if m != nil {
		for _, n := range m.Nodes {
			for _, g := range n.Guests {
				guests[g.ID] = g
			}
		}
	}
	for _, w := range without {
		g, ok := guests[int64(w.VMID)]
		if !ok {
			g = Guest{ID: int64(w.VMID), Name: w.Name, Kind: "vm"}
			if w.Type == "lxc" {
				g.Kind = "container"
			}
		}
		if !g.Operator {
			b.Without = append(b.Without, g)
		}
	}
	slices.SortFunc(b.Without, func(a, b Guest) int { return cmp.Compare(a.ID, b.ID) })
	return b
}

// isRunOf reports whether a run with this command, "INFO: starting new backup job: vzdump 101
// 102 --storage nas", is one of the job. The order of the options differs from run to run.
func isRunOf(command string, j proxmox.BackupJob) bool {
	_, args, ok := strings.Cut(command, ": vzdump ")
	if !ok {
		return false
	}
	words := strings.Fields(args)
	option := func(name string) string {
		if i := slices.Index(words, "--"+name); i >= 0 && i+1 < len(words) {
			return strings.Trim(words[i+1], "'")
		}
		return ""
	}
	if option("storage") != j.Storage || (option("all") == "1") != (j.All == 1) || option("pool") != j.Pool {
		return false
	}
	var ids []int64
	for _, w := range words {
		n, err := strconv.ParseInt(w, 10, 64)
		if err != nil {
			break // the options begin
		}
		ids = append(ids, n)
	}
	slices.Sort(ids)
	return slices.Equal(ids, numbers(j.VMIDs)) && slices.Equal(numbers(option("exclude")), numbers(j.Exclude))
}

// numbers returns the numbers in "102,101", sorted.
func numbers(list string) []int64 {
	out := []int64{}
	for w := range strings.SplitSeq(list, ",") {
		if n, err := strconv.ParseInt(strings.TrimSpace(w), 10, 64); err == nil {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}
