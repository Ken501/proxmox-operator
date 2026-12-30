package ui

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestContents(t *testing.T) {
	c := contents([]proxmox.Volume{
		{VolID: "local:vm-7-disk-0", Content: "images", Size: 5, VMID: 7},
		{VolID: "local:iso/old.iso", Content: "iso", Size: 1, Created: 10},
		{VolID: "local:7/vm-7-disk-1.raw", Content: "images", VMID: 7},
		{VolID: "local:backup/ct/8/2026:01", Content: "backup", Size: 2, Created: 20, VMID: 8},
	})
	want := []Volume{{"ct/8/2026:01", "backup", 2, 20, 8}, {"old.iso", "iso", 1, 10, 0}, {"7/vm-7-disk-1.raw", "images", 0, 0, 7}, {"vm-7-disk-0", "images", 5, 0, 7}}
	if c.Total != 4 || c.Size != 8 || !slices.Equal(c.Volumes, want) {
		t.Errorf("contents = %+v, want %+v", c, want)
	}
	var many []proxmox.Volume
	for i := range maxVolumes + 3 {
		many = append(many, proxmox.Volume{VolID: fmt.Sprintf("a:%d", i), Size: 1, Created: proxmox.Int(i)})
	}
	if c := contents(many); c.Total != maxVolumes+3 || c.Size != maxVolumes+3 || len(c.Volumes) != maxVolumes || c.Volumes[0].Name != fmt.Sprint(maxVolumes+2) {
		t.Errorf("of many: total %d, size %d, %d volumes, first %+v", c.Total, c.Size, len(c.Volumes), c.Volumes[0])
	}
}

func TestContentsAPI(t *testing.T) {
	st := func(node, name string, shared proxmox.Int, status string) proxmox.Resource {
		return proxmox.Resource{Type: "storage", Node: node, Storage: name, Shared: shared, Status: status, MaxDisk: 100}
	}
	pve := &fakePVE{resources: []proxmox.Resource{
		{Type: "node", Node: "pve1", Status: "online"}, {Type: "node", Node: "pve2", Status: "online"}, {Type: "node", Node: "pve3", Status: "online"},
		st("pve1", "local", 0, "available"), st("pve2", "local", 0, "available"),
		st("pve3", "nas", 1, "available"), st("pve1", "nas", 1, "unknown"), st("pve2", "nas", 1, "available"),
		st("pve1", "gone", 1, "unknown"),
	}, volumes: []proxmox.Volume{{VolID: "x:iso/a.iso", Content: "iso"}}}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ask := func(query string, code int) string {
		t.Helper()
		w := get(s.Handler(), "localhost", "/api/contents?"+query)
		if w.Code != code || strings.Contains(w.Body.String(), "192.0.2.10") {
			t.Errorf("%s = %d %s, want %d", query, w.Code, w.Body.String(), code)
		}
		return w.Body.String()
	}
	var c Contents
	if err := json.Unmarshal([]byte(ask("storage=local&node=pve2", 200)), &c); err != nil || c.Total != 1 || c.Volumes[0].Name != "a.iso" {
		t.Errorf("contents = %+v, %v", c, err)
	}
	ask("storage=local&node=pve1", 200)
	ask("storage=nas", 200)
	ask("storage=nas", 200) // from memory
	ask("storage=gone", http.StatusConflict)
	for _, q := range []string{"", "storage=local", "storage=nas&node=pve1", "storage=local&node=pve3", "storage=local&node=pve9", "storage=../../x&node=pve1"} {
		ask(q, http.StatusNotFound)
	}
	// The node where the shared storage isn't available isn't asked for it.
	if want := []string{"pve2 local", "pve1 local", "pve2 nas"}; !slices.Equal(pve.contentsAsked, want) {
		t.Errorf("asked %q, want %q", pve.contentsAsked, want)
	}
	now = now.Add(contentsRefresh)
	pve.volumesErr = errors.New("dial 192.0.2.10")
	ask("storage=nas", http.StatusBadGateway)
	now = now.Add(retryAfter)
	pve.volumesErr = &proxmox.APIError{StatusCode: http.StatusForbidden}
	ask("storage=nas", http.StatusForbidden)
	if n := len(pve.contentsAsked); n != 5 {
		t.Errorf("asked %d times, want 5", n)
	}
}

func TestContentsWithoutAMap(t *testing.T) {
	s := NewServer(&fakePVE{err: errors.New("away")}, "", nil, nil, logr.Discard())
	if w := get(s.Handler(), "localhost", "/api/contents?storage=local&node=pve1"); w.Code != http.StatusNotFound {
		t.Errorf("= %d", w.Code)
	}
}
