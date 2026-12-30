package ui

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/go-logr/logr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

func setTo(n proxmox.Int) *proxmox.Int { return &n }

func TestRules(t *testing.T) {
	got := rules([]proxmox.FirewallRule{
		{Type: "in", Action: "ACCEPT", Enable: 1, Proto: "tcp", Source: "+dc/admins", Sport: "1", Dest: "dc/web", Dport: "22", Iface: "net0", Comment: "x\n"},
		{Type: "in", Action: "ACCEPT", Enable: 1, Proto: "icmp", ICMPType: "echo-request"},
		{Type: "in", Action: "DROP", Macro: "SSH", Errors: map[string]string{"source": "no"}},
		{Type: "group", Action: "web", Enable: 1, Errors: map[string]string{"source": "no such set\n", "dport": "bad"}},
	})
	want := []Rule{
		{"in", "ACCEPT", "tcp from +dc/admins from port 1 to dc/web to port 22 on net0", "x", Healthy, ""},
		{"in", "ACCEPT", "icmp echo-request", "", Healthy, ""},
		{"in", "DROP", "SSH", "", Stopped, ""},
		{"group", "web", "", "", Failed, "Proxmox skips it: dport: bad; source: no such set"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("rules = %+v", got)
	}
}

const (
	nodePath = "/nodes/pve1/firewall"
	vmPath   = "/nodes/pve1/qemu/11/firewall"
)

func TestFirewallStates(t *testing.T) {
	on, off := proxmox.FirewallOptions{Enable: setTo(1)}, proxmox.FirewallOptions{Enable: setTo(0)}
	broken := []proxmox.FirewallRule{{Type: "in", Enable: 1, Errors: map[string]string{"a": "b"}}}
	both := proxmox.VMConfig{"net0": "virtio=A,firewall=1", "net1": "virtio=B,firewall=1", "net2x": "", "netmask": ""}
	for name, c := range map[string]struct {
		ask, path    string
		cluster, own proxmox.FirewallOptions
		config       proxmox.VMConfig
		rules        []proxmox.FirewallRule
		err          error
		state        State
		reason       string
		in, out      string
	}{
		"cluster, nothing set":     {ask: "", state: Stopped, in: "DROP", out: "ACCEPT"},
		"cluster, on":              {cluster: proxmox.FirewallOptions{Enable: setTo(1), PolicyIn: "REJECT", PolicyOut: "DROP"}, state: Warning, reason: "skips", in: "REJECT", out: "DROP"},
		"node, nothing set":        {ask: "?node=pve1", path: nodePath, cluster: on, state: Healthy, in: "DROP", out: "ACCEPT"},
		"node, off":                {ask: "?node=pve1", path: nodePath, cluster: on, own: off, state: Stopped},
		"node, cluster off":        {ask: "?node=pve1", path: nodePath, state: Stopped, reason: "cluster's firewall is off"},
		"node, cluster unreadable": {ask: "?node=pve1", path: nodePath, err: errors.New("x"), state: Unknown, reason: "can't be read"},
		"node, broken rule":        {ask: "?node=pve1", path: nodePath, cluster: on, rules: broken, state: Warning, reason: "skips", in: "DROP", out: "ACCEPT"},
		"node, off, broken rule":   {ask: "?node=pve1", path: nodePath, cluster: on, own: off, rules: broken, state: Stopped},
		"VM, nothing set":          {ask: "?guest=11", path: vmPath, cluster: on, config: both, state: Stopped},
		"VM, off":                  {ask: "?guest=11", path: vmPath, cluster: on, own: off, config: both, state: Stopped},
		"VM, on":                   {ask: "?guest=11", path: vmPath, cluster: on, own: on, config: both, state: Healthy, in: "DROP", out: "ACCEPT"},
		"VM, no cards":             {ask: "?guest=11", path: vmPath, cluster: on, own: on, state: Healthy, in: "DROP", out: "ACCEPT"},
		"VM, cluster off":          {ask: "?guest=11", path: vmPath, own: on, config: both, state: Warning, reason: "cluster's firewall is off", in: "DROP", out: "ACCEPT"},
		"VM, cluster unreadable":   {ask: "?guest=11", path: vmPath, own: on, err: errors.New("x"), state: Unknown, reason: "can't be read", in: "DROP", out: "ACCEPT"},
		"VM, one card left out":    {ask: "?guest=11", path: vmPath, cluster: on, own: on, config: proxmox.VMConfig{"net0": "firewall=1", "net1": "virtio=B", "net2": "firewall=0"}, state: Warning, reason: "not for net1, net2", in: "DROP", out: "ACCEPT"},
		"VM, all cards left out":   {ask: "?guest=11", path: vmPath, cluster: on, own: on, config: proxmox.VMConfig{"net0": "virtio=B"}, state: Warning, reason: "not for any network card", in: "DROP", out: "ACCEPT"},
		"VM, broken rule":          {ask: "?guest=11", path: vmPath, cluster: on, own: on, config: both, rules: broken, state: Warning, reason: "skips", in: "DROP", out: "ACCEPT"},
	} {
		pve := example()
		pve.fwOptions = map[string]proxmox.FirewallOptions{proxmox.ClusterFirewall: c.cluster}
		if c.path != "" {
			pve.fwOptions[c.path] = c.own
		}
		// A mistake in a rule of the cluster doesn't turn its firewall off.
		pve.fwRules = map[string][]proxmox.FirewallRule{proxmox.ClusterFirewall: broken}
		if c.path != "" {
			pve.fwRules[c.path] = c.rules
		}
		pve.fwErr = map[string]error{proxmox.ClusterFirewall: c.err}
		pve.fwConfig = c.config
		f := askFirewall(t, NewServer(pve, "", nil, nil, logr.Discard()), c.ask, 200)
		if f.State != c.state || !strings.Contains(f.Reason, c.reason) || (f.Reason == "") != (c.reason == "") || f.In != c.in || f.Out != c.out {
			t.Errorf("%s = %+v", name, f)
		}
	}
}

func askFirewall(t *testing.T, s *Server, query string, code int) (f Firewall) {
	t.Helper()
	w := get(s.Handler(), "localhost", "/api/firewall"+query)
	if w.Code != code || strings.Contains(w.Body.String(), "192.0.2.10") || strings.Contains(w.Body.String(), "SECRET") {
		t.Fatalf("%s = %d %s, want %d", query, w.Code, w.Body.String(), code)
	}
	if code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &f); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestFirewallAPI(t *testing.T) {
	pve := example()
	pve.fwGroups = []proxmox.FirewallName{{Group: "web", Comment: "x\n"}, {Group: "db"}}
	pve.fwSets, pve.fwAliases = []proxmox.FirewallName{{Name: "a/b"}}, []proxmox.FirewallName{{Name: "p", CIDR: "192.0.2.1"}}
	pve.fwRules = map[string][]proxmox.FirewallRule{"web": {{Action: "of web", Enable: 1}}, proxmox.ClusterFirewall: {{Action: "of all", Enable: 1}}}
	pve.fwEntries = make([]proxmox.IPSetEntry, maxSetEntries+1)
	pve.fwEntries[0] = proxmox.IPSetEntry{CIDR: "192.0.2.0/24", NoMatch: 1, Comment: "c", Errors: map[string]string{"cidr": "bad"}}
	pve.fwConfig = proxmox.VMConfig{"cipassword": "SECRET", "description": "SECRET"}
	s := NewServer(pve, "", nil, nil, logr.Discard())

	c := askFirewall(t, s, "", 200)
	if len(c.Groups) != 2 || c.Groups[0].Name != "db" || c.Groups[1] != (FirewallName{Name: "web", Comment: "x"}) || len(c.Sets) != 1 || c.Aliases[0] != (FirewallName{Name: "p", CIDR: "192.0.2.1"}) || c.Rules[0].Action != "of all" {
		t.Errorf("cluster = %+v", c)
	}
	if g := askFirewall(t, s, "?group=web", 200); len(g.Rules) != 1 || g.Rules[0].Action != "of web" {
		t.Errorf("group = %+v", g)
	}
	set := askFirewall(t, s, "?set="+url.QueryEscape("a/b"), 200)
	if len(set.Entries) != maxSetEntries || set.Total != maxSetEntries+1 || set.Entries[0] != (SetEntry{"192.0.2.0/24", true, "c", "Proxmox skips it: cidr: bad"}) || set.Entries[1].Except {
		t.Errorf("set = %+v of %d", set.Entries[:2], set.Total)
	}
	askFirewall(t, s, "?guest=11", 200) // nothing else of its configuration may be in the answer
	askFirewall(t, s, "?guest=13", 200)
	if !slices.Contains(pve.fwAsked, "/nodes/pve1/lxc/13/firewall") || !slices.Contains(pve.fwAsked, vmPath+" config") {
		t.Errorf("asked for %q", pve.fwAsked)
	}
	// Proxmox isn't asked for what it didn't name.
	before := len(pve.fwAsked)
	for _, q := range []string{"?group=other", "?group=a/b", "?set=web", "?node=other", "?node=", "?guest=999", "?guest=x", "?guest=../11"} {
		askFirewall(t, s, q, http.StatusNotFound)
	}
	askFirewall(t, s, "?guest=11", 200)
	if len(pve.fwAsked) != before {
		t.Errorf("asked again: %q", pve.fwAsked[before:])
	}
}

func TestFirewallErrors(t *testing.T) {
	pve := example()
	pve.fwErr = map[string]error{proxmox.ClusterFirewall: &proxmox.APIError{StatusCode: http.StatusForbidden}, nodePath + " rules": errors.New("dial 192.0.2.10"), vmPath: errors.New("dial 192.0.2.10")}
	s := NewServer(pve, "", nil, nil, logr.Discard())
	for q, code := range map[string]int{"": 403, "?group=x": 403, "?set=x": 403, "?node=pve1": 502, "?guest=11": 502} {
		askFirewall(t, s, q, code)
	}
}
