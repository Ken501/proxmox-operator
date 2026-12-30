package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// Version returns the API's version. Every valid token may call it, so it also
// checks the URL and the token.
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.do(ctx, http.MethodGet, "/version", nil, &v)
	return v, err
}

// Resources lists the cluster resources of a type that the token may see.
func (c *Client) Resources(ctx context.Context, typ ResourceType) ([]Resource, error) {
	var rs []Resource
	err := c.do(ctx, http.MethodGet, "/cluster/resources", url.Values{"type": {string(typ)}}, &rs)
	return rs, err
}

// AllResources lists the cluster resources of every type that the token may see.
func (c *Client) AllResources(ctx context.Context) ([]Resource, error) {
	var rs []Resource
	err := c.do(ctx, http.MethodGet, "/cluster/resources", nil, &rs)
	return rs, err
}

// ClusterStatus returns the state of the cluster and its nodes. It needs Sys.Audit on /.
func (c *Client) ClusterStatus(ctx context.Context) ([]ClusterStatus, error) {
	var ss []ClusterStatus
	err := c.do(ctx, http.MethodGet, "/cluster/status", nil, &ss)
	return ss, err
}

// Storages lists the storage definitions the token may see.
func (c *Client) Storages(ctx context.Context) ([]Storage, error) {
	var ss []Storage
	err := c.do(ctx, http.MethodGet, "/storage", nil, &ss)
	return ss, err
}

// Sample is the average use of a node, VM or container in a stretch of time. What Proxmox
// didn't measure then, for example because it was off, is nil.
type Sample struct {
	// Time is in seconds since 1970.
	Time Int `json:"time"`
	// CPU is the used share of MaxCPU, from 0 to 1.
	CPU    *Float `json:"cpu"`
	MaxCPU *Float `json:"maxcpu"`
	// The memory of VMs and containers, in bytes.
	Mem    *Float `json:"mem"`
	MaxMem *Float `json:"maxmem"`
	// The memory of nodes, in bytes.
	MemUsed  *Float `json:"memused"`
	MemTotal *Float `json:"memtotal"`
	// These are in bytes per second. Nodes have no DiskRead and DiskWrite.
	NetIn     *Float `json:"netin"`
	NetOut    *Float `json:"netout"`
	DiskRead  *Float `json:"diskread"`
	DiskWrite *Float `json:"diskwrite"`
}

// NodeUsage returns how a node was used in the last "hour", "day", "week" or "month", the
// oldest first. It needs Sys.Audit on the node.
func (c *Client) NodeUsage(ctx context.Context, node, timeframe string) ([]Sample, error) {
	return c.usage(ctx, "/nodes/"+url.PathEscape(node), timeframe)
}

// GuestUsage is NodeUsage for a VM or container; typ is "qemu" or "lxc". It needs VM.Audit.
func (c *Client) GuestUsage(ctx context.Context, node, typ string, vmid int64, timeframe string) ([]Sample, error) {
	return c.usage(ctx, fmt.Sprintf("/nodes/%s/%s/%d", url.PathEscape(node), url.PathEscape(typ), vmid), timeframe)
}

func (c *Client) usage(ctx context.Context, path, timeframe string) ([]Sample, error) {
	var ss []Sample
	err := c.do(ctx, http.MethodGet, path+"/rrddata", url.Values{"timeframe": {timeframe}, "cf": {"AVERAGE"}}, &ss)
	return ss, err
}
