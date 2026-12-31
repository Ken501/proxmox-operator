package proxmox

import (
	"context"
	"net/http"
	"testing"
)

func TestPCIMappings(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api2/json/cluster/mapping/pci" {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":[{"digest":"e20d","id":"gpu","type":"pci","map":[
			"node=pve1,path=0000:01:00,id=10de:1234,iommugroup=1",
			"id=10de:1234,path=0000:02:00.0;0000:02:00.1,node=pve1",
			"node=pve1,path=0000:01:00,id=10de:1234,iommugroup=1",
			"node=pve10,path=0000:01:00,id=10de:1234", "node=pve3,id=10de:1234"]},{"id":"vgpu","mdev":1,"map":[]}]}`))
	})
	ms, err := c.PCIMappings(context.Background())
	if err != nil || len(ms) != 2 || ms[0].Mdev != 0 || ms[1].Mdev != 1 || ms[1].ID != "vgpu" {
		t.Fatalf("mappings = %+v, %v", ms, err)
	}
	for node, want := range map[string]int{"pve1": 2, "pve10": 1, "pve2": 0, "pve3": 0} {
		if got := ms[0].DevicesOn(node); got != want {
			t.Errorf("%s has %d devices, want %d", node, got, want)
		}
	}
}
