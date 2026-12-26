package proxmox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// TaskStatus is the state of a Proxmox task.
type TaskStatus struct {
	// Status is "running" or "stopped".
	Status string `json:"status"`
	// ExitStatus is "OK" for a task that succeeded, otherwise the error. Set once
	// the task stopped.
	ExitStatus string `json:"exitstatus"`
}

// Done reports whether the task has stopped.
func (t TaskStatus) Done() bool { return t.Status == "stopped" }

// Err returns the task's error, or nil when it succeeded or still runs.
func (t TaskStatus) Err() error {
	if !t.Done() || t.ExitStatus == "OK" || strings.HasPrefix(t.ExitStatus, "WARNINGS") {
		return nil
	}
	return &TaskError{ExitStatus: t.ExitStatus}
}

// TaskError is the error of a task that started and then failed.
type TaskError struct{ ExitStatus string }

func (e *TaskError) Error() string { return "proxmox task failed: " + e.ExitStatus }

// IsTaskError reports whether err is the error of a task.
func IsTaskError(err error) bool {
	var taskErr *TaskError
	return errors.As(err, &taskErr)
}

// TaskStatus reads the status of the task upid.
func (c *Client) TaskStatus(ctx context.Context, upid string) (TaskStatus, error) {
	node, err := upidNode(upid)
	if err != nil {
		return TaskStatus{}, err
	}
	var ts TaskStatus
	err = c.do(ctx, http.MethodGet, fmt.Sprintf("/nodes/%s/tasks/%s/status", url.PathEscape(node), url.PathEscape(upid)), nil, &ts)
	return ts, err
}

// WaitTask polls the task until it stops or timeout passes, and returns its error.
// An empty upid is a synchronous operation that already finished.
func (c *Client) WaitTask(ctx context.Context, upid string, timeout time.Duration) error {
	if upid == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		ts, err := c.TaskStatus(ctx, upid)
		if err != nil {
			return err
		}
		if ts.Done() {
			return ts.Err()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for task %s: %w", upid, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// upidNode returns the node a task runs on. UPIDs look like
// UPID:pve1:000A1B2C:0123ABCD:6702F1C0:qmclone:9000:user@pve!token:
func upidNode(upid string) (string, error) {
	parts := strings.Split(upid, ":")
	if len(parts) < 3 || parts[0] != "UPID" || parts[1] == "" {
		return "", fmt.Errorf("proxmox: %q is not a task ID", upid)
	}
	return parts[1], nil
}
