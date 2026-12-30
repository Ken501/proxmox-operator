package proxmox

import (
	"context"
	"net/http"
	"testing"
)

func TestPower(t *testing.T) {
	var asked string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		asked = r.Method + " " + r.URL.String()
		_, _ = w.Write([]byte(`{"data":"UPID:pve1:x"}`))
	})
	upid, err := c.Power(context.Background(), "pve1", 7, false, PowerShutdown)
	if err != nil || upid != "UPID:pve1:x" || asked != "POST /api2/json/nodes/pve1/qemu/7/status/shutdown" {
		t.Errorf("= %q, %v after %s", upid, err, asked)
	}
	if _, err := c.Power(context.Background(), "pve1", 8, true, PowerStart); err != nil || asked != "POST /api2/json/nodes/pve1/lxc/8/status/start" {
		t.Errorf("a container: %v after %s", err, asked)
	}
}
