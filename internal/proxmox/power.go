package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// PowerAction is a way to change whether a guest runs.
type PowerAction string

// The power actions.
const (
	PowerStart PowerAction = "start"
	// PowerReboot and PowerShutdown ask the guest, and fail when it doesn't answer.
	PowerReboot   PowerAction = "reboot"
	PowerShutdown PowerAction = "shutdown"
	// PowerStop is like pulling the plug.
	PowerStop PowerAction = "stop"
)

// Power does a on a VM, or a container, and returns the task. It needs VM.PowerMgmt.
func (c *Client) Power(ctx context.Context, node string, vmid int, container bool, a PowerAction) (string, error) {
	kind := "qemu"
	if container {
		kind = "lxc"
	}
	var upid string
	err := c.do(ctx, http.MethodPost, fmt.Sprintf("/nodes/%s/%s/%d/status/%s", url.PathEscape(node), kind, vmid, a), nil, &upid)
	return upid, err
}
