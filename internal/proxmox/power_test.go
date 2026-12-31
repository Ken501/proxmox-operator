package proxmox

import (
	"context"
	"net/http"
	"strings"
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

// A stop ends a shutdown that still waits for the guest, where Proxmox can do that.
func TestPowerStop(t *testing.T) {
	for name, tt := range map[string]struct {
		code int // of the first answer
		want string
	}{"overrules": {200, "1"}, "HA or old": {400, "1,"}, "not allowed": {403, "1"}} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.PostFormValue("overrule-shutdown"))
				if len(asked) == 1 && tt.code != 200 {
					w.WriteHeader(tt.code)
					return
				}
				_, _ = w.Write([]byte(`{"data":"UPID:pve1:x"}`))
			})
			_, err := c.Power(context.Background(), "pve1", 7, false, PowerStop)
			if got := strings.Join(asked, ","); got != tt.want || (err != nil) != (tt.code == 403) {
				t.Errorf("asked %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}
