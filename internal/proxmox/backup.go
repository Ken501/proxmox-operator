package proxmox

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// BackupJob is a scheduled backup.
type BackupJob struct {
	ID       string `json:"id"`
	Schedule string `json:"schedule"`
	// Enabled is nil when the job doesn't say, which means that it is on.
	Enabled *Int   `json:"enabled"`
	Comment string `json:"comment"`
	Storage string `json:"storage"`
	// Node is where it runs, or empty for all nodes.
	Node string `json:"node"`
	// VMIDs has numbers separated by commas. All is 1 for every guest but those in Exclude, and
	// Pool is set for the guests of a resource pool.
	VMIDs   string `json:"vmid"`
	All     Int    `json:"all"`
	Exclude string `json:"exclude"`
	Pool    string `json:"pool"`
	NextRun Int    `json:"next-run"` // seconds since 1970
}

// GuestRef names a VM or container.
type GuestRef struct {
	VMID Int    `json:"vmid"`
	Name string `json:"name"`
	Type string `json:"type"` // qemu, lxc
}

// BackupJobs lists the scheduled backups. It needs Sys.Audit on /.
func (c *Client) BackupJobs(ctx context.Context) ([]BackupJob, error) {
	var js []BackupJob
	err := c.do(ctx, http.MethodGet, "/cluster/backup", nil, &js)
	return js, err
}

// NotBackedUp lists the guests that no backup job covers. It needs Sys.Audit on /.
func (c *Client) NotBackedUp(ctx context.Context) ([]GuestRef, error) {
	var gs []GuestRef
	err := c.do(ctx, http.MethodGet, "/cluster/backup-info/not-backed-up", nil, &gs)
	return gs, err
}

// BackupTasks lists a node's latest backup runs, the newest first, also running ones.
func (c *Client) BackupTasks(ctx context.Context, node string, limit int) ([]Task, error) {
	var ts []Task
	err := c.do(ctx, http.MethodGet, "/nodes/"+url.PathEscape(node)+"/tasks", url.Values{"typefilter": {"vzdump"}, "source": {"all"}, "limit": {strconv.Itoa(limit)}}, &ts)
	return ts, err
}
