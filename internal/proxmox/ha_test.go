package proxmox

import (
	"context"
	"net/http"
	"testing"
)

func TestAvailability(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := map[string]string{
			"/api2/json/cluster/ha/status/current": `[{"id":"quorum","node":"pve1","quorate":1,"status":"OK","type":"quorum"},{"id":"service:vm:7","type":"service","sid":"vm:7","node":"pve1","state":"started","request_state":"started","group":"g","status":"vm:7 (pve1, started)"}]`,
			"/api2/json/nodes/pve1/replication":    `[{"id":"7-0","guest":"7","type":"local","target":"pve2","source":"pve1","last_sync":5,"fail_count":2,"error":"x","next_sync":9,"duration":1.5,"disable":1,"pid":3}]`,
		}[r.URL.Path]
		if !ok {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":` + answer + `}`))
	})
	es, err := c.HAStatus(context.Background())
	if err != nil || len(es) != 2 || es[1] != (HAEntry{"service", "pve1", "vm:7 (pve1, started)", "vm:7", "started", "started", "g", ""}) {
		t.Errorf("status = %+v, %v", es, err)
	}
	js, err := c.ReplicationJobs(context.Background(), "pve1")
	if err != nil || len(js) != 1 || js[0] != (ReplicationJob{"7-0", 7, "pve2", "", 1, "", 5, 9, 2, "x", 3}) {
		t.Errorf("jobs = %+v, %v", js, err)
	}
}
