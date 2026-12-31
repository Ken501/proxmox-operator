package proxmox

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"testing"
)

func TestFirewall(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := map[string]string{
			"/api2/json/cluster/firewall/options":        `{"enable":1,"policy_in":"REJECT","digest":"x"}`,
			"/api2/json/nodes/pve1/firewall/options":     `{"digest":"x"}`,
			"/api2/json/nodes/pve1/lxc/7/firewall/rules": `[{"pos":0,"type":"in","action":"ACCEPT","enable":"1","proto":"icmp","icmp-type":"any","errors":{"source":"bad"}}]`,
			"/api2/json/cluster/firewall/groups":         `[{"group":"web","digest":"x","comment":"c"}]`,
			"/api2/json/cluster/firewall/groups/web":     `[{"pos":0,"type":"in","action":"DROP","enable":0,"dport":"22"}]`,
			"/api2/json/cluster/firewall/ipset":          `[{"name":"admins","digest":"x"}]`,
			"/api2/json/cluster/firewall/ipset/admins":   `[{"cidr":"192.0.2.0/24","nomatch":1}]`,
			"/api2/json/cluster/firewall/aliases":        `[{"name":"a","cidr":"192.0.2.1","ipversion":4}]`,
			"/api2/json/nodes/pve1/lxc/7/config":         `{"net0":"name=eth0,firewall=1","cores":2,"lxc":[["a","b"]]}`,
		}[r.URL.Path]
		if !ok {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":` + answer + `}`))
	})
	ctx := context.Background()
	check := func(what string, got any, err error, want any) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, %v", what, got, err)
		}
	}
	one := Int(1)
	o, err := c.FirewallOptions(ctx, ClusterFirewall)
	check("options", o, err, FirewallOptions{Enable: &one, PolicyIn: "REJECT"})
	o, err = c.FirewallOptions(ctx, NodeFirewall("pve1"))
	check("a node's options", o, err, FirewallOptions{})
	rs, err := c.FirewallRules(ctx, GuestFirewall("pve1", "lxc", 7))
	check("rules", rs, err, []FirewallRule{{Type: "in", Action: "ACCEPT", Enable: 1, Proto: "icmp", ICMPType: "any", Errors: map[string]string{"source": "bad"}}})
	gs, err := c.SecurityGroups(ctx)
	check("groups", gs, err, []FirewallName{{Group: "web", Comment: "c"}})
	rs, err = c.SecurityGroupRules(ctx, "web")
	check("a group's rules", rs, err, []FirewallRule{{Type: "in", Action: "DROP", Dport: "22"}})
	ss, err := c.IPSets(ctx, ClusterFirewall)
	check("sets", ss, err, []FirewallName{{Name: "admins"}})
	es, err := c.IPSet(ctx, ClusterFirewall, "admins")
	check("a set", es, err, []IPSetEntry{{CIDR: "192.0.2.0/24", NoMatch: 1}})
	as, err := c.FirewallAliases(ctx, ClusterFirewall)
	check("aliases", as, err, []FirewallName{{Name: "a", CIDR: "192.0.2.1"}})
	cfg, err := c.GuestConfig(ctx, "pve1", "lxc", 7)
	check("the network card", cfg["net0"], err, "name=eth0,firewall=1")
}

func TestChangeFirewall(t *testing.T) {
	c, reqs := recordingClient(t, func(request) (int, string) { return 200, `{"data":null}` })
	ctx, vm, one, zero := context.Background(), GuestFirewall("pve1", "qemu", 101), Int(1), Int(0)
	if err := errors.Join(
		c.SetFirewallOptions(ctx, vm, FirewallOptions{Enable: &one, DHCP: &zero, PolicyIn: "DROP"}),
		c.AddFirewallRule(ctx, vm, FirewallRule{Type: "in", Action: "ACCEPT", Enable: 1, Proto: "tcp", Source: "192.0.2.0/24", Dport: "22", Comment: "a b"}),
		c.DeleteFirewallRule(ctx, vm, FirewallRule{Pos: 3, Digest: "abc"}),
	); err != nil {
		t.Fatal(err)
	}
	const path = "/api2/json/nodes/pve1/qemu/101/firewall"
	for i, want := range []struct {
		method, path string
		form         url.Values
	}{
		{http.MethodPut, path + "/options", url.Values{"enable": {"1"}, "dhcp": {"0"}, "policy_in": {"DROP"}}},
		{http.MethodPost, path + "/rules", url.Values{"type": {"in"}, "action": {"ACCEPT"}, "enable": {"1"}, "proto": {"tcp"}, "source": {"192.0.2.0/24"}, "dport": {"22"}, "comment": {"a b"}}},
		{http.MethodDelete, path + "/rules/3", url.Values{"digest": {"abc"}}},
	} {
		r := (*reqs)[i]
		sent := r.form
		if r.method == http.MethodDelete {
			sent = r.query
		}
		if r.method != want.method || r.path != want.path || sent.Encode() != want.form.Encode() {
			t.Errorf("request = %s %s %v, want %+v", r.method, r.path, sent, want)
		}
	}
}
