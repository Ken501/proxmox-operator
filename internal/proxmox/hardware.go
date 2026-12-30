package proxmox

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Disk is a disk of a node.
type Disk struct {
	Device string `json:"devpath"` // /dev/sda
	Model  string `json:"model"`
	Type   string `json:"type"` // ssd, hdd, nvme, usb, unknown
	Size   Int    `json:"size"`
	// Health is what the disk says about itself: PASSED or OK, or for example FAILED!, or
	// UNKNOWN when it can't be asked.
	Health  string  `json:"health"`
	Wearout Wearout `json:"wearout"`
	// Used is what is on it, for example LVM or ZFS.
	Used string   `json:"used"`
	OSDs []string `json:"osdid-list"`
}

// Wearout is how much of an SSD's life is left in percent, as Proxmox passes it on: a number,
// or N/A when the disk doesn't tell.
type Wearout struct {
	Known bool
	Left  int
}

// UnmarshalJSON accepts 97, "97", "N/A" and null.
func (w *Wearout) UnmarshalJSON(b []byte) error {
	left, err := strconv.ParseFloat(strings.Trim(string(b), `"`), 64)
	*w = Wearout{Known: err == nil, Left: int(left)}
	if err != nil {
		w.Left = 0
	}
	return nil
}

// Interface is a network interface of a node.
type Interface struct {
	Name string `json:"iface"`
	Type string `json:"type"` // eth, bridge, bond, vlan, OVSBridge and others
	// Active is 1 when it is up, Autostart when it comes up with the node.
	Active    Int    `json:"active"`
	Autostart Int    `json:"autostart"`
	CIDR      string `json:"cidr"`
	CIDR6     string `json:"cidr6"`
	// Ports are the interfaces that a bridge or bond consists of, separated by spaces.
	BridgePorts string `json:"bridge_ports"`
	BondPorts   string `json:"slaves"`
	OVSPorts    string `json:"ovs_ports"`
	VLAN        Int    `json:"vlan-id"`
	VLANDevice  string `json:"vlan-raw-device"`
}

// Disks lists the disks of a node, without its partitions. The node asks each disk for its
// health, so this can take a moment. It needs Sys.Audit on the node.
func (c *Client) Disks(ctx context.Context, node string) ([]Disk, error) {
	var ds []Disk
	err := c.do(ctx, http.MethodGet, "/nodes/"+url.PathEscape(node)+"/disks/list", nil, &ds)
	return ds, err
}

// Interfaces lists the network interfaces of a node. It needs Sys.Audit on the node.
func (c *Client) Interfaces(ctx context.Context, node string) ([]Interface, error) {
	var is []Interface
	err := c.do(ctx, http.MethodGet, "/nodes/"+url.PathEscape(node)+"/network", nil, &is)
	return is, err
}
