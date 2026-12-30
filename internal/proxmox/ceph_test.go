package proxmox

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestCeph(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := map[string]string{
			"/api2/json/cluster/ceph/status": `{"health":{"status":"HEALTH_OK","checks":{}},"quorum_names":["pve1"],"pgmap":{"bytes_used":5}}`,
			"/api2/json/nodes/pve1/ceph/osd": `{"flags":"","root":{"leaf":0,"children":[{"type":"root","id":"-1","children":[
				{"type":"host","name":"pve1","children":[{"type":"osd","name":"osd.0","host":"pve1","id":"0","in":1,"status":"up","percent_used":14.5}]},
				{"type":"host","name":"pve2","children":[{"type":"osd","name":"osd.1","host":"pve2","id":"1","in":0,"status":"down"}]}]}]}}`,
			"/api2/json/nodes/pve1/ceph/pool": `[{"pool_name":"vms","size":3,"min_size":2,"percent_used":0.15}]`,
		}[r.URL.Path]
		if !ok {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":` + answer + `}`))
	})
	ctx := context.Background()
	if s, err := c.CephStatus(ctx); err != nil || s.Health.Status != "HEALTH_OK" || s.PGMap.BytesUsed != 5 || s.QuorumNames[0] != "pve1" {
		t.Errorf("status = %+v, %v", s, err)
	}
	osds, err := c.CephOSDs(ctx, "pve1")
	if err != nil || len(osds) != 2 || osds[0].Name != "osd.0" || osds[0].PercentUsed != 14.5 || osds[1].Host != "pve2" || osds[1].Status != "down" {
		t.Errorf("OSDs = %+v, %v", osds, err)
	}
	if ps, err := c.CephPools(ctx, "pve1"); err != nil || len(ps) != 1 || ps[0].Size != 3 || ps[0].PercentUsed != 0.15 {
		t.Errorf("pools = %+v, %v", ps, err)
	}
}

func TestIsNoCeph(t *testing.T) {
	for err, want := range map[error]bool{
		&APIError{StatusCode: 500, Message: "binary not installed: /usr/bin/ceph-mon"}:                                       true,
		&APIError{StatusCode: 500, Message: "pveceph configuration not initialized - missing '/etc/pve/ceph.conf'"}:          true,
		&APIError{StatusCode: 500, Message: "ceph not fully configured - missing '/etc/pve/priv/ceph.client.admin.keyring'"}: false,
		&APIError{StatusCode: 500, Message: "got timeout"}:                                                                   false,
		errors.New("binary not installed"):                                                                                   false,
	} {
		if got := IsNoCeph(err); got != want {
			t.Errorf("%v: %v, want %v", err, got, want)
		}
	}
}
