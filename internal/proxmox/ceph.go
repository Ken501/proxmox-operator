package proxmox

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// CephStatus is the state of the Ceph cluster that runs on the Proxmox nodes. It has only the
// parts that are used here.
type CephStatus struct {
	Health struct {
		// Status is HEALTH_OK, HEALTH_WARN or HEALTH_ERR.
		Status string `json:"status"`
		// Checks are what is wrong, by Ceph's name for it, such as OSD_DOWN.
		Checks map[string]CephCheck `json:"checks"`
	} `json:"health"`
	MonMap struct {
		Mons []struct {
			Name string `json:"name"`
		} `json:"mons"`
	} `json:"monmap"`
	// QuorumNames are the monitors that work together at the moment.
	QuorumNames []string `json:"quorum_names"`
	PGMap       struct {
		BytesUsed  Int `json:"bytes_used"`
		BytesTotal Int `json:"bytes_total"`
		// Bytes per second. They are missing when there is nothing to do.
		ReadBytes     Float `json:"read_bytes_sec"`
		WriteBytes    Float `json:"write_bytes_sec"`
		RecoveryBytes Float `json:"recovering_bytes_per_sec"`
		States        []struct {
			Name  string `json:"state_name"`
			Count Int    `json:"count"`
		} `json:"pgs_by_state"`
	} `json:"pgmap"`
}

// CephCheck is something that is wrong with Ceph.
type CephCheck struct {
	Severity string `json:"severity"` // like CephStatus.Health.Status
	Summary  struct {
		Message string `json:"message"`
	} `json:"summary"`
	Detail []struct {
		Message string `json:"message"`
	} `json:"detail"`
	// Muted checks don't count for the health.
	Muted bool `json:"muted"`
}

// CephOSD is a disk of Ceph.
type CephOSD struct {
	Name        string `json:"name"` // osd.0
	Host        string `json:"host"`
	DeviceClass string `json:"device_class"`
	Status      string `json:"status"` // up, down
	// In is 1 when Ceph keeps data on it.
	In           Int   `json:"in"`
	PercentUsed  Float `json:"percent_used"` // from 0 to 100
	TotalSpace   Int   `json:"total_space"`
	BytesUsed    Int   `json:"bytes_used"`
	ApplyLatency Float `json:"apply_latency_ms"`
}

// CephPool is a pool of Ceph.
type CephPool struct {
	Name string `json:"pool_name"`
	Type string `json:"type"` // replicated, erasure
	// Size is how many copies there are of everything, MinSize how many must be there for the
	// pool to work.
	Size        Int   `json:"size"`
	MinSize     Int   `json:"min_size"`
	BytesUsed   Int   `json:"bytes_used"`   // with all copies
	PercentUsed Float `json:"percent_used"` // from 0 to 1
}

// CephStatus returns the state of Ceph. It needs Sys.Audit or Datastore.Audit on /, like the
// other calls about Ceph. IsNoCeph tells whether an error means that there is no Ceph.
func (c *Client) CephStatus(ctx context.Context) (CephStatus, error) {
	var s CephStatus
	err := c.do(ctx, http.MethodGet, "/cluster/ceph/status", nil, &s)
	return s, err
}

// CephOSDs lists the OSDs of the whole cluster. node is one that has Ceph.
func (c *Client) CephOSDs(ctx context.Context, node string) ([]CephOSD, error) {
	type item struct {
		CephOSD
		Type     string `json:"type"` // root, host, osd and others
		Children []item `json:"children"`
	}
	var tree struct {
		Root item `json:"root"`
	}
	if err := c.do(ctx, http.MethodGet, "/nodes/"+url.PathEscape(node)+"/ceph/osd", nil, &tree); err != nil {
		return nil, err
	}
	var osds []CephOSD
	var walk func(i item)
	walk = func(i item) {
		if i.Type == "osd" {
			osds = append(osds, i.CephOSD)
		}
		for _, child := range i.Children {
			walk(child)
		}
	}
	walk(tree.Root)
	return osds, nil
}

// CephPools lists the pools. node is one that has Ceph.
func (c *Client) CephPools(ctx context.Context, node string) ([]CephPool, error) {
	var ps []CephPool
	err := c.do(ctx, http.MethodGet, "/nodes/"+url.PathEscape(node)+"/ceph/pool", nil, &ps)
	return ps, err
}

// IsNoCeph reports whether err says that Ceph isn't installed or was never set up, and not
// that something is wrong with it.
func IsNoCeph(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (strings.HasPrefix(apiErr.Message, "binary not installed") || strings.HasPrefix(apiErr.Message, "pveceph configuration not initialized"))
}
