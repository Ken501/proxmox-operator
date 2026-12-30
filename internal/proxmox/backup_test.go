package proxmox

import (
	"context"
	"net/http"
	"testing"
)

func TestBackups(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := map[string]string{
			"/api2/json/cluster/backup":                    `[{"id":"a","schedule":"03:00","enabled":1,"vmid":"101,102","storage":"nas","next-run":7,"mailto":"someone@example.com"},{"id":"b","all":1,"exclude":"5"}]`,
			"/api2/json/cluster/backup-info/not-backed-up": `[{"vmid":103,"name":"db","type":"lxc"}]`,
			"/api2/json/nodes/pve1/tasks":                  `[{"upid":"x","starttime":5}]`,
		}[r.URL.Path]
		if !ok || (r.URL.Path == "/api2/json/nodes/pve1/tasks" && r.URL.RawQuery != "limit=9&source=all&typefilter=vzdump") {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":` + answer + `}`))
	})
	ctx := context.Background()
	js, err := c.BackupJobs(ctx)
	if err != nil || len(js) != 2 || js[0].VMIDs != "101,102" || *js[0].Enabled != 1 || js[0].NextRun != 7 || js[1].Enabled != nil || js[1].All != 1 || js[1].Exclude != "5" {
		t.Errorf("jobs = %+v, %v", js, err)
	}
	if gs, err := c.NotBackedUp(ctx); err != nil || len(gs) != 1 || gs[0] != (GuestRef{103, "db", "lxc"}) {
		t.Errorf("guests = %+v, %v", gs, err)
	}
	if ts, err := c.BackupTasks(ctx, "pve1", 9); err != nil || len(ts) != 1 || ts[0].UPID != "x" {
		t.Errorf("tasks = %+v, %v", ts, err)
	}
}
