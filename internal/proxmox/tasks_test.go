package proxmox

import (
	"context"
	"net/http"
	"slices"
	"testing"
)

func TestTaskList(t *testing.T) {
	const upid = "UPID:pve1:00:00:00:qmstart:7:root@pam!a/b:"
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := map[string]string{
			"/api2/json/cluster/tasks":                     `[{"upid":"a","node":"pve1","type":"qmstart","id":"7","user":"a@pve","tokenid":"b","starttime":5,"endtime":"6","status":"OK"},{"upid":"b","starttime":7}]`,
			"/api2/json/nodes/pve1/tasks/" + upid + "/log": `[{"n":1,"t":"first"},{"n":2,"t":"TASK OK"}]`,
		}[r.URL.Path]
		if !ok {
			t.Errorf("asked for %s", r.URL)
		}
		if r.URL.Path != "/api2/json/cluster/tasks" && (r.URL.Query().Get("limit") != "9" || r.URL.EscapedPath() == r.URL.Path) {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":` + answer + `}`))
	})
	ts, err := c.Tasks(context.Background())
	if err != nil || len(ts) != 2 || ts[0] != (Task{"a", "pve1", "qmstart", "7", "a@pve", "b", 5, 6, "OK"}) || ts[1].End != 0 {
		t.Errorf("tasks = %+v, %v", ts, err)
	}
	if ls, err := c.TaskLog(context.Background(), "pve1", upid, 9); err != nil || !slices.Equal(ls, []string{"first", "TASK OK"}) {
		t.Errorf("log = %q, %v", ls, err)
	}
}
