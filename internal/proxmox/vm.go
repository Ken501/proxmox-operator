package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// IsNotFound reports whether err says the VM or volume doesn't exist. Proxmox
// answers 500 with "does not exist" for a missing VM.
func IsNotFound(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.StatusCode == http.StatusNotFound ||
		(apiErr.StatusCode == http.StatusInternalServerError && strings.Contains(apiErr.Message, "does not exist"))
}

// IsForbidden reports whether err says that the token lacks a permission. With rights that
// come from a resource pool, Proxmox also answers so for a VM that no longer exists.
func IsForbidden(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}

// IsTransient reports whether err only says that Proxmox was too busy or couldn't be
// reached: a request or a storage command timed out, the connection failed, or another
// task held a lock. The operation may still have happened.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	var apiErr *APIError
	switch {
	case errors.As(err, &netErr):
		return true
	case errors.As(err, &apiErr) && (apiErr.StatusCode >= 502 && apiErr.StatusCode <= 504 || apiErr.StatusCode >= 595 && apiErr.StatusCode <= 599):
		// 595 to 599 are Proxmox's own: the node it passed the request to didn't answer.
		return true
	}
	return IsLocked(err) || strings.Contains(err.Error(), "got timeout")
}

// IsLocked reports whether err says that another task held a lock for too long, for example
// the one of a shared storage while several VMs are cloned.
func IsLocked(err error) bool {
	return err != nil && slices.ContainsFunc([]string{"can't lock file", "got lock timeout", "got lock request timeout"},
		func(s string) bool { return strings.Contains(err.Error(), s) })
}

// NextID returns the next free VMID, within the datacenter's next-id range.
func (c *Client) NextID(ctx context.Context) (int, error) {
	var id Int
	err := c.do(ctx, http.MethodGet, "/cluster/nextid", nil, &id)
	return int(id), err
}

// VMIDFree reports whether no guest uses vmid, including guests the token can't see.
func (c *Client) VMIDFree(ctx context.Context, vmid int) (bool, error) {
	var id Int
	err := c.do(ctx, http.MethodGet, "/cluster/nextid", url.Values{"vmid": {strconv.Itoa(vmid)}}, &id)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
		return false, nil
	}
	return err == nil, err
}

// VMConfig is a VM's configuration. Proxmox sends numbers and strings; all values
// are kept as strings.
type VMConfig map[string]string

// UnmarshalJSON turns every value into its string form.
func (c *VMConfig) UnmarshalJSON(b []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	out := make(VMConfig, len(raw))
	for k, v := range raw {
		var s string
		if json.Unmarshal(v, &s) == nil {
			out[k] = s
			continue
		}
		out[k] = string(v)
	}
	*c = out
	return nil
}

// VMConfig reads a VM's current configuration.
func (c *Client) VMConfig(ctx context.Context, node string, vmid int) (VMConfig, error) {
	var cfg VMConfig
	err := c.do(ctx, http.MethodGet, vmPath(node, vmid, "/config"), nil, &cfg)
	return cfg, err
}

// UpdateVMConfig changes a VM's configuration and returns the task, or "" when Proxmox
// made the change at once. Keys listed in params["delete"] are removed, along with the
// volumes of disks, which can take minutes on slow storage.
func (c *Client) UpdateVMConfig(ctx context.Context, node string, vmid int, params url.Values) (string, error) {
	var upid *string
	err := c.do(ctx, http.MethodPost, vmPath(node, vmid, "/config"), params, &upid)
	if upid == nil {
		return "", err
	}
	return *upid, err
}

// VMStatus is a VM's runtime status.
type VMStatus struct {
	// Status is "running" or "stopped".
	Status string `json:"status"`
	// Lock is set while an operation such as a clone holds the VM.
	Lock string `json:"lock"`
}

// VMStatus reads a VM's runtime status.
func (c *Client) VMStatus(ctx context.Context, node string, vmid int) (VMStatus, error) {
	var s VMStatus
	err := c.do(ctx, http.MethodGet, vmPath(node, vmid, "/status/current"), nil, &s)
	return s, err
}

// CloneOptions describe a clone of a template.
type CloneOptions struct {
	NewID       int
	Name        string
	Description string
	// Pool the clone is added to.
	Pool string
	// Storage for the clone's disks. Linked clones stay on the template's.
	Storage string
	// Linked makes a clone that shares the template's data, instead of a full one.
	Linked bool
	// Target node; empty means the template's node.
	Target string
}

// CloneVM starts a clone of vmid on node and returns its task.
func (c *Client) CloneVM(ctx context.Context, node string, vmid int, opts CloneOptions) (string, error) {
	params := url.Values{
		"newid": {strconv.Itoa(opts.NewID)},
		"full":  {"1"},
		"name":  {opts.Name},
	}
	setIf(params, "description", opts.Description)
	setIf(params, "pool", opts.Pool)
	if opts.Linked {
		params.Set("full", "0") // Proxmox refuses a storage then
	} else {
		setIf(params, "storage", opts.Storage)
	}
	if opts.Target != "" && opts.Target != node {
		params.Set("target", opts.Target)
	}
	var upid string
	err := c.do(ctx, http.MethodPost, vmPath(node, vmid, "/clone"), params, &upid)
	return upid, err
}

// ResizeDisk grows disk (for example "scsi0") to size, an absolute size such as
// "32768M". It returns the task, or "" when Proxmox resized synchronously.
func (c *Client) ResizeDisk(ctx context.Context, node string, vmid int, disk, size string) (string, error) {
	var upid *string
	err := c.do(ctx, http.MethodPut, vmPath(node, vmid, "/resize"), url.Values{"disk": {disk}, "size": {size}}, &upid)
	if upid == nil {
		return "", err
	}
	return *upid, err
}

// StartVM starts a VM and returns the task.
func (c *Client) StartVM(ctx context.Context, node string, vmid int) (string, error) {
	var upid string
	err := c.do(ctx, http.MethodPost, vmPath(node, vmid, "/status/start"), nil, &upid)
	return upid, err
}

// StopVM powers a VM off immediately and returns the task.
func (c *Client) StopVM(ctx context.Context, node string, vmid int) (string, error) {
	var upid string
	err := c.do(ctx, http.MethodPost, vmPath(node, vmid, "/status/stop"), nil, &upid)
	return upid, err
}

// ShutdownVM asks the guest to shut down and returns the task. A VM that still runs after
// timeout is powered off.
func (c *Client) ShutdownVM(ctx context.Context, node string, vmid int, timeout time.Duration) (string, error) {
	var upid string
	params := url.Values{"timeout": {strconv.Itoa(int(timeout.Seconds()))}, "forceStop": {"1"}}
	err := c.do(ctx, http.MethodPost, vmPath(node, vmid, "/status/shutdown"), params, &upid)
	return upid, err
}

// DeleteVM destroys a stopped VM with its disks and returns the task.
func (c *Client) DeleteVM(ctx context.Context, node string, vmid int) (string, error) {
	var upid string
	err := c.do(ctx, http.MethodDelete, vmPath(node, vmid, ""), url.Values{"destroy-unreferenced-disks": {"1"}}, &upid)
	return upid, err
}

func vmPath(node string, vmid int, suffix string) string {
	return fmt.Sprintf("/nodes/%s/qemu/%d%s", url.PathEscape(node), vmid, suffix)
}

func setIf(params url.Values, key, value string) {
	if value != "" {
		params.Set(key, value)
	}
}

// GuestInterface is a network interface the QEMU guest agent reports.
type GuestInterface struct {
	Name            string    `json:"name"`
	HardwareAddress string    `json:"hardware-address"`
	IPAddresses     []GuestIP `json:"ip-addresses"`
}

// GuestIP is an address of a guest interface.
type GuestIP struct {
	Address string `json:"ip-address"`
	// Type is "ipv4" or "ipv6".
	Type   string `json:"ip-address-type"`
	Prefix Int    `json:"prefix"`
}

// GuestNetworkInterfaces asks the VM's QEMU guest agent for its network interfaces.
// It needs VM.Monitor on Proxmox VE 8 and VM.GuestAgent.Audit on 9.
func (c *Client) GuestNetworkInterfaces(ctx context.Context, node string, vmid int) ([]GuestInterface, error) {
	var out struct {
		Result []GuestInterface `json:"result"`
	}
	err := c.do(ctx, http.MethodGet, vmPath(node, vmid, "/agent/network-get-interfaces"), nil, &out)
	return out.Result, err
}

// GuestFile reads a file of the guest through the VM's QEMU guest agent. It needs VM.Monitor on
// Proxmox VE 8 and VM.GuestAgent.FileRead on 9.
func (c *Client) GuestFile(ctx context.Context, node string, vmid int, path string) (string, error) {
	var out struct {
		Content string `json:"content"`
	}
	err := c.do(ctx, http.MethodGet, vmPath(node, vmid, "/agent/file-read"), url.Values{"file": {path}}, &out)
	return out.Content, err
}

// GuestMountPoints lists where the guest's file systems are mounted, as its QEMU guest agent
// reports them.
func (c *Client) GuestMountPoints(ctx context.Context, node string, vmid int) ([]string, error) {
	var out struct {
		Result []struct {
			MountPoint string `json:"mountpoint"`
		} `json:"result"`
	}
	err := c.do(ctx, http.MethodGet, vmPath(node, vmid, "/agent/get-fsinfo"), nil, &out)
	var points []string
	for _, fs := range out.Result {
		points = append(points, fs.MountPoint)
	}
	return points, err
}

// GuestHostName asks the VM's QEMU guest agent for the guest's host name.
func (c *Client) GuestHostName(ctx context.Context, node string, vmid int) (string, error) {
	var out struct {
		Result struct {
			HostName string `json:"host-name"`
		} `json:"result"`
	}
	err := c.do(ctx, http.MethodGet, vmPath(node, vmid, "/agent/get-host-name"), nil, &out)
	return out.Result.HostName, err
}
