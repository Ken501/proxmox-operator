package ui

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func TestDisks(t *testing.T) {
	left := func(n int) proxmox.Wearout { return proxmox.Wearout{Known: true, Left: n} }
	for _, c := range []struct {
		health string
		left   proxmox.Wearout
		worn   int // -1 when it isn't known
		state  State
		reason string
	}{
		{"PASSED", left(97), 3, Healthy, ""},
		{"OK", left(11), 89, Healthy, ""},
		{"PASSED", left(10), 90, Warning, "90%"},
		{"PASSED", left(0), 100, Warning, "past its rated life"},
		{"PASSED", left(-20), 120, Warning, "120%"}, // NVMe
		{"PASSED", left(218), 138, Warning, "138%"}, // it went on with 255 after 0
		{"PASSED", left(255), 101, Warning, "101%"},
		{"PASSED", left(300), -1, Healthy, ""},
		{"PASSED", proxmox.Wearout{}, -1, Healthy, ""},
		{"UNKNOWN", proxmox.Wearout{}, -1, Unknown, ""},
		{"UNKNOWN", left(218), 138, Warning, "138%"},
		{"FAILED!", left(218), 138, Failed, "FAILED!"},
	} {
		d := buildDisks([]proxmox.Disk{{Device: "/dev/sda", Health: c.health, Wearout: c.left}})[0]
		worn := -1
		if d.Worn != nil {
			worn = *d.Worn
		}
		if worn != c.worn || d.State != c.state || !strings.Contains(d.Reason, c.reason) || (d.Reason == "") != (c.reason == "") {
			t.Errorf("%s with %+v left = %d%% worn, %s %q", c.health, c.left, worn, d.State, d.Reason)
		}
	}
	ds := buildDisks([]proxmox.Disk{{Device: "/dev/sdb", Used: "LVM", OSDs: []string{"3", "4"}}, {Device: "/dev/sda", Used: "LVM"}})
	if ds[0].Name != "sda" || ds[0].Use != "LVM" || ds[1].Use != "Ceph osd.3, osd.4" {
		t.Errorf("disks = %+v", ds)
	}
}

func TestNetworks(t *testing.T) {
	ns := buildNetworks([]proxmox.Interface{
		{Name: "eno2", Type: "eth"},
		{Name: "vmbr0", Type: "bridge", Active: 1, Autostart: 1, CIDR: "192.0.2.1/24", CIDR6: "2001:db8::1/64", BridgePorts: "bond0"},
		{Name: "bond0", Type: "bond", Autostart: 1, BondPorts: "eno1 eno3"},
		{Name: "vmbr0.7", Type: "vlan", Active: 1, VLAN: 7, VLANDevice: "vmbr0"},
	})
	var got []string
	for _, n := range ns {
		got = append(got, n.Name+" "+string(n.State))
	}
	if !slices.Equal(got, []string{"bond0 warning", "vmbr0 healthy", "vmbr0.7 healthy", "eno2 stopped"}) {
		t.Errorf("networks = %q", got)
	}
	if ns[0].Reason == "" || !slices.Equal(ns[0].Ports, []string{"eno1", "eno3"}) || !slices.Equal(ns[1].Addresses, []string{"192.0.2.1/24", "2001:db8::1/64"}) || ns[2].VLAN != 7 || ns[2].Device != "vmbr0" {
		t.Errorf("networks = %+v", ns)
	}
}

func TestHardwareAPI(t *testing.T) {
	pve := example()
	pve.disks = []proxmox.Disk{{Device: "/dev/sda", Health: "PASSED"}}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	ask := func(calls int) (hs []Hardware) {
		t.Helper()
		w := get(s.Handler(), "localhost", "/api/hardware")
		if err := json.Unmarshal(w.Body.Bytes(), &hs); err != nil || w.Code != http.StatusOK || strings.Contains(w.Body.String(), "192.0.2.10") {
			t.Fatalf("= %d %s, %v", w.Code, w.Body.String(), err)
		}
		// pve2 is offline, and isn't asked.
		if len(pve.hardwareNodes) != calls || slices.Contains(pve.hardwareNodes, "pve2") {
			t.Errorf("asked %q, want %d calls of pve1", pve.hardwareNodes, calls)
		}
		return hs
	}
	ask(1)
	if hs := ask(1); len(hs) != 1 || hs[0].Node != "pve1" || len(hs[0].Disks) != 1 || hs[0].Networks == nil || hs[0].Missing != "" {
		t.Errorf("hardware = %+v", hs)
	}
	now = now.Add(time.Minute)
	ask(1)
	now = now.Add(hardwareRefresh)
	pve.diskErr = errors.New("dial 192.0.2.10")
	if hs := ask(2); !strings.Contains(hs[0].Missing, "at the moment") || len(hs[0].Disks) != 1 {
		t.Errorf("an error = %+v, want it told, and the disks that were known", hs)
	}
	now = now.Add(time.Minute)
	pve.diskErr = nil
	if hs := ask(3); hs[0].Missing != "" {
		t.Errorf("after an error = %+v, want it asked again soon", hs)
	}
}

func TestHardwareNotAllowed(t *testing.T) {
	pve := example()
	pve.diskErr = &proxmox.APIError{StatusCode: http.StatusForbidden}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	if h := s.currentHardware(t.Context())[0]; !strings.Contains(h.Missing, "Sys.Audit") || h.Disks != nil || h.Networks == nil {
		t.Errorf("= %+v", h)
	}
}

func TestHardwareWithoutAMap(t *testing.T) {
	pve := example()
	pve.err = errors.New("away")
	s := NewServer(pve, "", nil, nil, logr.Discard())
	if w := get(s.Handler(), "localhost", "/api/hardware"); strings.TrimSpace(w.Body.String()) != "[]" {
		t.Errorf("= %s", w.Body)
	}
}
