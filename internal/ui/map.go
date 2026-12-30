// Package ui serves a web page with a map of the Proxmox cluster. It only reads, except
// for the actions of chosen groups, see actions.go.
package ui

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// State is how an item on the map is doing.
type State string

// The states of items.
const (
	Healthy State = "healthy"
	Busy    State = "busy"
	Warning State = "warning"
	Failed  State = "failed"
	Stopped State = "stopped"
	// Unknown is also the state of what the token may not read.
	Unknown State = "unknown"
)

// Shares of a disk in use from which a storage is shown as a warning or as failed.
const (
	storageWarning = 0.85
	storageFull    = 0.95
)

// Map is what the page shows. It has no fields for descriptions or cloud-init data, which
// may contain secrets.
type Map struct {
	Cluster Cluster   `json:"cluster"`
	Nodes   []Node    `json:"nodes"`
	Shared  []Storage `json:"shared"`
}

// Cluster is the Proxmox cluster, or a single server without one.
type Cluster struct {
	Name   string `json:"name"`
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// Usage is how much of something is in use. Total is 0 when it isn't known.
type Usage struct {
	Used  float64 `json:"used"`
	Total float64 `json:"total"`
}

// Node is a Proxmox node with what is on it.
type Node struct {
	Name   string `json:"name"`
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
	// CPU is in cores, Memory in bytes, Uptime in seconds.
	CPU      Usage     `json:"cpu"`
	Memory   Usage     `json:"memory"`
	Uptime   int64     `json:"uptime"`
	Guests   []Guest   `json:"guests"`
	Storages []Storage `json:"storages"`
}

// Guest is a VM, a container or a template.
type Guest struct {
	ID     int64    `json:"id"`
	Name   string   `json:"name"`
	Kind   string   `json:"kind"` // vm, container, template
	State  State    `json:"state"`
	Reason string   `json:"reason,omitempty"`
	Pool   string   `json:"pool,omitempty"`
	Tags   []string `json:"tags"`
	CPU    Usage    `json:"cpu"`
	Memory Usage    `json:"memory"`
	Uptime int64    `json:"uptime"`
	// Operator is true for what is in the operator's resource pool.
	Operator bool `json:"operator"`
}

// Storage is a storage of one node, or one that nodes share.
type Storage struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	State  State  `json:"state"`
	Reason string `json:"reason,omitempty"`
	Usage  Usage  `json:"usage"`

	node string // one that can be asked for its contents, or empty
}

// Reader is the part of the Proxmox client that the page needs.
type Reader interface {
	AllResources(ctx context.Context) ([]proxmox.Resource, error)
	ClusterStatus(ctx context.Context) ([]proxmox.ClusterStatus, error)
	CephStatus(ctx context.Context) (proxmox.CephStatus, error)
	CephOSDs(ctx context.Context, node string) ([]proxmox.CephOSD, error)
	CephPools(ctx context.Context, node string) ([]proxmox.CephPool, error)
	Disks(ctx context.Context, node string) ([]proxmox.Disk, error)
	Interfaces(ctx context.Context, node string) ([]proxmox.Interface, error)
	StorageContent(ctx context.Context, node, storage, content string) ([]proxmox.Volume, error)
	Tasks(ctx context.Context) ([]proxmox.Task, error)
	TaskLog(ctx context.Context, node, upid string, limit int) ([]string, error)
	BackupJobs(ctx context.Context) ([]proxmox.BackupJob, error)
	NotBackedUp(ctx context.Context) ([]proxmox.GuestRef, error)
	BackupTasks(ctx context.Context, node string, limit int) ([]proxmox.Task, error)
	FirewallOptions(ctx context.Context, firewall string) (proxmox.FirewallOptions, error)
	FirewallRules(ctx context.Context, firewall string) ([]proxmox.FirewallRule, error)
	SecurityGroups(ctx context.Context) ([]proxmox.FirewallName, error)
	SecurityGroupRules(ctx context.Context, group string) ([]proxmox.FirewallRule, error)
	IPSets(ctx context.Context, firewall string) ([]proxmox.FirewallName, error)
	IPSet(ctx context.Context, firewall, name string) ([]proxmox.IPSetEntry, error)
	FirewallAliases(ctx context.Context, firewall string) ([]proxmox.FirewallName, error)
	GuestConfig(ctx context.Context, node, typ string, vmid int64) (proxmox.VMConfig, error)
	SDNZones(ctx context.Context) ([]proxmox.SDNObject, error)
	SDNVnets(ctx context.Context) ([]proxmox.SDNObject, error)
	SDNSubnets(ctx context.Context, vnet string) ([]proxmox.SDNObject, error)
	SDNZoneStatus(ctx context.Context, node string) ([]proxmox.SDNStatus, error)
	SDNVnetStatus(ctx context.Context, node, zone string) ([]proxmox.SDNStatus, error)
	HAStatus(ctx context.Context) ([]proxmox.HAEntry, error)
	ReplicationJobs(ctx context.Context, node string) ([]proxmox.ReplicationJob, error)
	NodeUsage(ctx context.Context, node, timeframe string) ([]proxmox.Sample, error)
	GuestUsage(ctx context.Context, node, typ string, vmid int64, timeframe string) ([]proxmox.Sample, error)
}

// readMap asks Proxmox for the map. pool is the operator's resource pool.
func readMap(ctx context.Context, pve Reader, pool string) (*Map, error) {
	resources, err := pve.AllResources(ctx)
	if err != nil {
		return nil, err
	}
	status, err := pve.ClusterStatus(ctx)
	mayNot := proxmox.IsStatus(err, http.StatusForbidden)
	if err != nil && !mayNot {
		return nil, err
	}
	m := buildMap(resources, status, pool)
	if mayNot {
		m.Cluster.Reason = "the token may not read the cluster's state: that needs Sys.Audit on /"
	}
	return m, nil
}

func buildMap(resources []proxmox.Resource, status []proxmox.ClusterStatus, pool string) *Map {
	m := &Map{Cluster: Cluster{State: Unknown}, Nodes: []Node{}, Shared: []Storage{}}
	nodes := map[string]*Node{}
	node := func(name string) *Node {
		if nodes[name] == nil {
			nodes[name] = &Node{Name: name, State: Unknown, Guests: []Guest{}, Storages: []Storage{},
				Reason: "the token may not read this node: that needs Sys.Audit on /nodes/" + name}
		}
		return nodes[name]
	}

	// The nodes first: how a guest is doing depends on its node.
	for _, r := range resources {
		if r.Type != "node" {
			continue
		}
		n := node(r.Node)
		n.CPU, n.Memory, n.Uptime = cpu(r), memory(r), int64(r.Uptime)
		switch r.Status {
		case "online":
			n.State, n.Reason = Healthy, ""
		case "offline":
			n.State, n.Reason = Failed, "Proxmox doesn't reach this node"
		}
	}
	single := true
	for _, s := range status {
		switch s.Type {
		case "cluster":
			single = false
			m.Cluster = Cluster{Name: s.Name, State: Healthy}
			if s.Quorate != 1 {
				m.Cluster.State, m.Cluster.Reason = Failed, "no quorum: too few nodes are there, so nothing can be changed or started"
			}
		case "node":
			if n := node(s.Name); s.Online != 1 {
				n.State, n.Reason = Failed, "the cluster doesn't reach this node"
			} else if n.State == Unknown {
				n.State, n.Reason = Healthy, ""
			}
		}
	}
	if single && len(status) > 0 {
		m.Cluster = Cluster{Name: status[0].Name, State: Healthy}
	}

	shared := map[string]Storage{}
	from := map[string]string{} // the first node on which each shared storage is available
	for _, r := range resources {
		switch r.Type {
		case "qemu", "lxc":
			n := node(r.Node)
			n.Guests = append(n.Guests, guest(r, n, pool))
		case "storage":
			s := storage(r)
			if s.State != Unknown {
				s.node = r.Node
			}
			if r.Shared != 1 {
				n := node(r.Node)
				n.Storages = append(n.Storages, s)
				continue
			}
			if old := from[s.Name]; s.node != "" && (old == "" || s.node < old) {
				from[s.Name] = s.node
			}
			// Each node reports a shared storage. It is as well as where it does worst.
			if old, ok := shared[s.Name]; !ok || severity(s.State) > severity(old.State) {
				if s.State == Unknown {
					s.Reason = "not available on " + r.Node
				}
				shared[s.Name] = s
			}
		}
	}

	for _, n := range nodes {
		slices.SortFunc(n.Guests, func(a, b Guest) int { return cmp.Compare(a.ID, b.ID) })
		slices.SortFunc(n.Storages, func(a, b Storage) int { return cmp.Compare(a.Name, b.Name) })
		m.Nodes = append(m.Nodes, *n)
	}
	slices.SortFunc(m.Nodes, func(a, b Node) int { return cmp.Compare(a.Name, b.Name) })
	for _, s := range shared {
		s.node = from[s.Name]
		m.Shared = append(m.Shared, s)
	}
	slices.SortFunc(m.Shared, func(a, b Storage) int { return cmp.Compare(a.Name, b.Name) })
	return m
}

func guest(r proxmox.Resource, n *Node, pool string) Guest {
	g := Guest{
		ID: int64(r.VMID), Name: r.Name, Kind: "vm", State: Unknown, Pool: r.Pool, Tags: r.TagList(),
		CPU: cpu(r), Memory: memory(r), Uptime: int64(r.Uptime), Operator: pool != "" && r.Pool == pool,
	}
	if g.Tags == nil {
		g.Tags = []string{}
	}
	switch {
	case r.Template == 1:
		g.Kind = "template"
	case r.Type == "lxc":
		g.Kind = "container"
	}
	switch {
	case n.State == Failed:
		// Proxmox keeps reporting the last state it knew.
		g.Reason = "its node can't be reached"
	case r.HAState == "error" || r.HAState == "fence":
		g.State, g.Reason = Failed, "Proxmox HA reports: "+r.HAState
	case r.Lock != "":
		g.State, g.Reason = Busy, "locked: "+r.Lock
	case r.Status == "running":
		g.State = Healthy
	case r.Status == "stopped":
		g.State = Stopped
	default:
		g.Reason = "Proxmox doesn't know its state"
	}
	return g
}

func storage(r proxmox.Resource) Storage {
	s := Storage{Name: r.Storage, Kind: r.PluginType, State: Unknown, Usage: Usage{float64(r.Disk), float64(r.MaxDisk)}}
	if r.Status != "available" {
		s.Reason = "not available"
		return s
	}
	s.State = Healthy
	if s.Usage.Total > 0 {
		used := s.Usage.Used / s.Usage.Total
		if used >= storageWarning {
			s.State, s.Reason = Warning, fmt.Sprintf("%.0f%% full", used*100)
		}
		if used >= storageFull {
			s.State = Failed
		}
	}
	return s
}

func severity(s State) int { return slices.Index([]State{Healthy, Warning, Unknown, Failed}, s) }

func cpu(r proxmox.Resource) Usage {
	return Usage{float64(r.CPU) * float64(r.MaxCPU), float64(r.MaxCPU)}
}

func memory(r proxmox.Resource) Usage { return Usage{float64(r.Mem), float64(r.MaxMem)} }
