package ui

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// contentsRefresh is how long a storage's contents are used again.
const contentsRefresh = time.Minute

// maxVolumes is how many volumes of a storage are passed on. Some have thousands of backups.
const maxVolumes = 500

// Contents is what is in a storage, as far as the token may see it.
type Contents struct {
	// Total and Size are of all volumes; Volumes has the newest ones.
	Total   int      `json:"total"`
	Size    int64    `json:"size"`
	Volumes []Volume `json:"volumes"`
}

// Volume is something in a storage.
type Volume struct {
	Name string `json:"name"`
	// Kind is what Proxmox calls it: iso, vztmpl, import, images, rootdir, backup or snippets.
	Kind    string `json:"kind"`
	Size    int64  `json:"size"`
	Created int64  `json:"created,omitempty"` // seconds since 1970
	Guest   int64  `json:"guest,omitempty"`   // the VM or container it belongs to
}

// serveContents answers /api/contents?storage=local&node=pve1, without a node for a shared
// storage. Only what is on the map can be asked for, so nothing from the request gets into a
// request to Proxmox.
func (s *Server) serveContents(w http.ResponseWriter, r *http.Request) {
	st := findStorage(s.current(r.Context()).Map, r.URL.Query().Get("node"), r.URL.Query().Get("storage"))
	if st == nil {
		http.Error(w, "this storage isn't on the map", http.StatusNotFound)
		return
	}
	if st.node == "" {
		http.Error(w, "this storage isn't available on any node", http.StatusConflict)
		return
	}
	serveKept(s, w, r, &s.contents, st.node+" "+st.Name, contentsRefresh, func(ctx context.Context) (*Contents, error) {
		volumes, err := s.pve.StorageContent(ctx, st.node, st.Name, "")
		return contents(volumes), err
	})
}

func findStorage(m *Map, node, name string) *Storage {
	if m == nil {
		return nil
	}
	storages := m.Shared
	if node != "" {
		i := slices.IndexFunc(m.Nodes, func(n Node) bool { return n.Name == node })
		if i < 0 {
			return nil
		}
		storages = m.Nodes[i].Storages
	}
	i := slices.IndexFunc(storages, func(s Storage) bool { return s.Name == name })
	if i < 0 {
		return nil
	}
	return &storages[i]
}

func contents(volumes []proxmox.Volume) *Contents {
	c := &Contents{Total: len(volumes), Volumes: []Volume{}}
	for _, v := range volumes {
		_, name, _ := strings.Cut(v.VolID, ":") // the storage
		// Storages with directories have one for each kind.
		if kind, rest, ok := strings.Cut(name, "/"); ok && kind == v.Content {
			name = rest
		}
		c.Size += int64(v.Size)
		c.Volumes = append(c.Volumes, Volume{Name: name, Kind: v.Content, Size: int64(v.Size), Created: int64(v.Created), Guest: int64(v.VMID)})
	}
	slices.SortFunc(c.Volumes, func(a, b Volume) int {
		return cmp.Or(cmp.Compare(b.Created, a.Created), cmp.Compare(a.Name, b.Name))
	})
	c.Volumes = c.Volumes[:min(len(c.Volumes), maxVolumes)]
	return c
}
