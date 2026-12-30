package ui

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"k8s.io/utils/ptr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func f(n float64) *proxmox.Float { return ptr.To(proxmox.Float(n)) }

func TestHistory(t *testing.T) {
	guest := history([]proxmox.Sample{
		{Time: 60, CPU: f(0.5), MaxCPU: f(4), Mem: f(1), MaxMem: f(8), NetIn: f(2), NetOut: f(3), DiskRead: f(4), DiskWrite: f(5)},
		{Time: 120}, // it was off
		{Time: 180, CPU: f(math.NaN()), MaxCPU: f(2), Mem: f(math.Inf(1)), MaxMem: f(16)},
	})
	if guest.CPUTotal != 2 || guest.MemoryTotal != 16 || len(guest.Points) != 3 {
		t.Fatalf("history = %+v, want the newest totals", guest)
	}
	p := guest.Points[0]
	if p.Time != 60 || *p.CPU != 2 || *p.Memory != 1 || *p.NetIn != 2 || *p.NetOut != 3 || *p.DiskRead != 4 || *p.DiskWrite != 5 {
		t.Errorf("point = %+v", p)
	}
	for _, p := range guest.Points[1:] {
		if p.CPU != nil || p.Memory != nil || p.NetIn != nil {
			t.Errorf("point = %+v, want what wasn't measured left out", p)
		}
	}
	node := history([]proxmox.Sample{{CPU: f(0.25), MaxCPU: f(8), MemUsed: f(3), MemTotal: f(32)}})
	if p := node.Points[0]; *p.CPU != 2 || *p.Memory != 3 || p.DiskRead != nil || node.MemoryTotal != 32 {
		t.Errorf("node = %+v %+v", node, p)
	}
	if b, err := json.Marshal(history(nil)); err != nil || !strings.Contains(string(b), `"points":[]`) {
		t.Errorf("nothing measured = %s, %v", b, err)
	}
}

func TestUsageAPI(t *testing.T) {
	pve := example()
	pve.samples = []proxmox.Sample{{Time: 60, CPU: f(0.5), MaxCPU: f(4)}}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ask := func(query string) (code int, body string) {
		w := get(s.Handler(), "localhost", "/api/usage?"+query)
		return w.Code, w.Body.String()
	}

	for query, want := range map[string]string{"item=node/pve1&time=hour": "pve1 hour", "item=guest/11&time=day": "pve1/qemu/11 day", "item=guest/13&time=month": "pve1/lxc/13 month"} {
		pve.asked = nil
		if code, body := ask(query); code != http.StatusOK || !strings.Contains(body, `"cpu":2`) || !slices.Equal(pve.asked, []string{want}) {
			t.Errorf("%s = %d %s, asked %q, want %q", query, code, body, pve.asked, want)
		}
	}
	pve.asked = nil
	for query, want := range map[string]int{
		"item=node/pve9&time=hour": 404, "item=node/&time=hour": 404, "item=&time=hour": 404, "item=guest/999&time=hour": 404, "item=guest/pve1&time=hour": 404,
		"item=node/11&time=hour": 404, "item=guest/011&time=hour": 404, "item=node/..%2Fstorage&time=hour": 404, "item=other/pve1&time=hour": 404,
		"item=guest/90&time=hour": 404, // a template
		"item=node/pve1":          400, "item=node/pve1&time=year": 400, "item=node/pve1&time=hour%26cf%3DMAX": 400,
	} {
		if code, _ := ask(query); code != want || len(pve.asked) != 0 {
			t.Errorf("%s = %d, want %d; asked %q", query, code, want, pve.asked)
		}
	}
}

func TestUsageIsAskedRarely(t *testing.T) {
	pve := example()
	s := NewServer(pve, "", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ask := func(query string, asked, code int) {
		t.Helper()
		w := get(s.Handler(), "localhost", "/api/usage?"+query)
		if w.Code != code || len(pve.asked) != asked || strings.Contains(w.Body.String(), "192.0.2.10") {
			t.Errorf("%s = %d %s, asked %d times, want %d and %d", query, w.Code, w.Body.String(), len(pve.asked), code, asked)
		}
	}
	const month, hour = "item=guest/11&time=month", "item=guest/11&time=hour"
	ask(month, 1, 200)
	ask(month, 1, 200)
	ask(hour, 2, 200)
	now = now.Add(timeframes["hour"])
	ask(month, 2, 200)
	ask(hour, 3, 200)

	// An error isn't kept as long as an answer would be.
	now = now.Add(timeframes["month"])
	pve.usageErr = errors.New("dial 192.0.2.10: refused")
	ask(month, 4, 502)
	ask(month, 4, 502)
	now = now.Add(timeframes["hour"])
	pve.usageErr = &proxmox.APIError{StatusCode: http.StatusForbidden}
	ask(month, 5, 403)
	now = now.Add(timeframes["hour"])
	pve.usageErr = nil
	ask(month, 6, 200)

	now = now.Add(timeframes["month"])
	ask(hour, 7, 200)
	if n := len(s.usage.entries); n != 1 {
		t.Errorf("%d answers are kept, want only the new one", n)
	}
}

func TestUsageWithoutAMap(t *testing.T) {
	pve := example()
	pve.err = errors.New("away")
	s := NewServer(pve, "", nil, nil, logr.Discard())
	if w := get(s.Handler(), "localhost", "/api/usage?item=node/pve1&time=hour"); w.Code != http.StatusNotFound || len(pve.asked) != 0 {
		t.Errorf("= %d, asked %q", w.Code, pve.asked)
	}
}
