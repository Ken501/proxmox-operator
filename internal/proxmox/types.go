package proxmox

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// Int is an integer the API sends either as a JSON number or as a string, as some
// Proxmox endpoints do.
type Int int64

// UnmarshalJSON accepts 1, "1" and null.
func (i *Int) UnmarshalJSON(b []byte) error {
	f, err := parseNumber(b)
	*i = Int(f)
	return err
}

// Float is a fraction the API sends either as a JSON number or as a string.
type Float float64

// UnmarshalJSON accepts 0.5, "0.5" and null.
func (f *Float) UnmarshalJSON(b []byte) error {
	n, err := parseNumber(b)
	*f = Float(n)
	return err
}

func parseNumber(b []byte) (float64, error) {
	b = bytes.Trim(b, `"`)
	if len(b) == 0 || string(b) == "null" {
		return 0, nil
	}
	f, err := strconv.ParseFloat(string(b), 64)
	if err != nil {
		return 0, fmt.Errorf("proxmox: %q is not a number", b)
	}
	return f, nil
}

// Version is the API's version information.
type Version struct {
	Release string `json:"release"`
	Version string `json:"version"`
	RepoID  string `json:"repoid"`
}

// ResourceType filters cluster resources.
type ResourceType string

// Resource types of /cluster/resources.
const (
	ResourceVM      ResourceType = "vm"
	ResourceNode    ResourceType = "node"
	ResourceStorage ResourceType = "storage"
)

// Resource is an entry of /cluster/resources: a VM or container, a node or a
// storage. Only the entries the token may see are returned.
type Resource struct {
	ID     string `json:"id"`
	Type   string `json:"type"` // qemu, lxc, node, storage, pool, sdn
	Node   string `json:"node"`
	Status string `json:"status"`
	// VMs and containers.
	VMID     Int    `json:"vmid"`
	Name     string `json:"name"`
	Template Int    `json:"template"`
	Tags     string `json:"tags"`
	Pool     string `json:"pool"`
	// HAState is empty for guests that Proxmox HA doesn't manage.
	HAState string `json:"hastate"`
	// VMs, containers and nodes.
	MaxCPU Int `json:"maxcpu"`
	MaxMem Int `json:"maxmem"`
	Mem    Int `json:"mem"`
	// CPU is the used share of MaxCPU, from 0 to 1.
	CPU Float `json:"cpu"`
	// Lock says what holds a VM or container at the moment, for example "clone" or "backup".
	Lock string `json:"lock"`
	// Uptime is in seconds.
	Uptime Int `json:"uptime"`
	// Storage.
	Storage string `json:"storage"`
	// PluginType is the kind of storage, for example "nfs".
	PluginType string `json:"plugintype"`
	Content    string `json:"content"`
	Shared     Int    `json:"shared"`
	// Nodes and storages, in bytes.
	Disk    Int `json:"disk"`
	MaxDisk Int `json:"maxdisk"`
}

// ClusterStatus is an entry of /cluster/status: the cluster itself, or one of its nodes.
type ClusterStatus struct {
	Type string `json:"type"` // cluster, node
	Name string `json:"name"`
	// Quorate is 1 when enough nodes are there for the cluster to make changes.
	Quorate Int `json:"quorate"`
	// Online is 1 when the cluster reaches the node.
	Online Int `json:"online"`
}

// IsTemplate reports whether the resource is a VM template.
func (r Resource) IsTemplate() bool { return r.Type == "qemu" && r.Template == 1 }

// TagList returns the resource's tags.
func (r Resource) TagList() []string { return splitList(r.Tags, ";") }

// Storage is a storage definition from /storage.
type Storage struct {
	Storage string `json:"storage"`
	Type    string `json:"type"`
	// Content is the comma-separated list of content types, for example "images,iso".
	Content string `json:"content"`
	// Nodes limits the storage to these comma-separated nodes; empty means all.
	Nodes   string `json:"nodes"`
	Shared  Int    `json:"shared"`
	Disable Int    `json:"disable"`
}

// Allows reports whether the storage accepts the content type, for example "iso".
func (s Storage) Allows(content string) bool {
	for _, c := range splitList(s.Content, ",") {
		if c == content {
			return true
		}
	}
	return false
}

// AvailableOn reports whether the storage can be used on the node.
func (s Storage) AvailableOn(node string) bool {
	nodes := splitList(s.Nodes, ",")
	if len(nodes) == 0 {
		return true
	}
	for _, n := range nodes {
		if n == node {
			return true
		}
	}
	return false
}

func splitList(s, sep string) []string {
	var out []string
	for _, v := range strings.Split(s, sep) {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
