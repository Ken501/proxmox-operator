package proxmox

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
)

// Task is a running or past task of the cluster.
type Task struct {
	UPID string `json:"upid"`
	Node string `json:"node"`
	Type string `json:"type"` // qmstart, vzdump and others
	// ID is what it is about, usually a VMID. It can be empty.
	ID      string `json:"id"`
	User    string `json:"user"`
	TokenID string `json:"tokenid"`
	Start   Int    `json:"starttime"` // seconds since 1970
	// End is 0, and Status empty, while it runs. Status is OK, "WARNINGS: 1", or the error.
	End    Int    `json:"endtime"`
	Status string `json:"status"`
}

// Tasks lists the running tasks and the latest past ones of each node. Without Sys.Audit on /,
// these are only the user's own.
func (c *Client) Tasks(ctx context.Context) ([]Task, error) {
	var ts []Task
	err := c.do(ctx, http.MethodGet, "/cluster/tasks", nil, &ts)
	return ts, err
}

// TaskLog returns the first lines of a task's log, at most limit. It needs Sys.Audit on the
// node.
func (c *Client) TaskLog(ctx context.Context, node, upid string, limit int) ([]string, error) {
	var ls []struct {
		Text string `json:"t"`
	}
	err := c.do(ctx, http.MethodGet, "/nodes/"+url.PathEscape(node)+"/tasks/"+url.PathEscape(upid)+"/log", url.Values{"limit": {strconv.Itoa(limit)}}, &ls)
	lines := make([]string, 0, len(ls))
	for _, l := range ls {
		lines = append(lines, l.Text)
	}
	return lines, err
}
