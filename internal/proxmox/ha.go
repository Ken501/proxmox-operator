package proxmox

import (
	"context"
	"net/http"
	"net/url"
)

// HAEntry is a line of the status of Proxmox HA.
type HAEntry struct {
	Type string `json:"type"` // quorum, master, lrm (a node's HA service), service (a guest)
	Node string `json:"node"`
	// Status is a text such as "pve1 (active, Wed Dec 30 17:09:42 2026)".
	Status string `json:"status"`
	// The others are only set for guests. SID is for example vm:101 or ct:102.
	SID   string `json:"sid"`
	State string `json:"state"` // started, stopped, error, fence, migrate and others
	// Wanted is the state that someone asked for.
	Wanted  string `json:"request_state"`
	Group   string `json:"group"`
	Comment string `json:"comment"`
}

// ReplicationJob copies the disks of a guest to another node.
type ReplicationJob struct {
	ID       string `json:"id"`
	Guest    Int    `json:"guest"`
	Target   string `json:"target"`
	Schedule string `json:"schedule"` // empty for every 15 minutes
	Disable  Int    `json:"disable"`
	Comment  string `json:"comment"`
	// LastSync is the last run that worked, in seconds since 1970, or 0.
	LastSync  Int `json:"last_sync"`
	NextSync  Int `json:"next_sync"`
	FailCount Int `json:"fail_count"`
	// Error is why the last run failed.
	Error string `json:"error"`
	// PID is set while it runs.
	PID Int `json:"pid"`
}

// HAStatus returns the status of Proxmox HA. It needs Sys.Audit on /.
func (c *Client) HAStatus(ctx context.Context) ([]HAEntry, error) {
	var es []HAEntry
	err := c.do(ctx, http.MethodGet, "/cluster/ha/status/current", nil, &es)
	return es, err
}

// ReplicationJobs lists the replication jobs of the guests on a node, as far as the token may
// see these guests.
func (c *Client) ReplicationJobs(ctx context.Context, node string) ([]ReplicationJob, error) {
	var js []ReplicationJob
	err := c.do(ctx, http.MethodGet, "/nodes/"+url.PathEscape(node)+"/replication", nil, &js)
	return js, err
}
