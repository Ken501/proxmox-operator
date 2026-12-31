package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// ClusterFirewall is the path of the cluster's firewall. All firewalls are read in the same way;
// NodeFirewall and GuestFirewall return the paths of the others.
const ClusterFirewall = "/cluster/firewall"

// NodeFirewall is the path of a node's firewall.
func NodeFirewall(node string) string { return "/nodes/" + url.PathEscape(node) + "/firewall" }

// GuestFirewall is the path of a guest's firewall; typ is "qemu" or "lxc".
func GuestFirewall(node, typ string, vmid int64) string {
	return guestPath(node, typ, vmid) + "/firewall"
}

func guestPath(node, typ string, vmid int64) string {
	return fmt.Sprintf("/nodes/%s/%s/%d", url.PathEscape(node), url.PathEscape(typ), vmid)
}

// FirewallOptions are the settings of a firewall. What isn't set has a default that depends on
// whose firewall it is.
type FirewallOptions struct {
	Enable    *Int   `json:"enable"`
	PolicyIn  string `json:"policy_in"`
	PolicyOut string `json:"policy_out"`
	// DHCP and NDP let a guest get addresses, whatever its rules say.
	DHCP *Int `json:"dhcp"`
	NDP  *Int `json:"ndp"`
}

// FirewallRule is a rule of a firewall. The first one that fits decides.
type FirewallRule struct {
	Pos      Int    `json:"pos"`
	Digest   string `json:"digest"` // of all rules, when it was read
	Type     string `json:"type"`   // in, out, forward, group
	Action   string `json:"action"` // ACCEPT, DROP, REJECT, or the name of a security group
	Enable   Int    `json:"enable"`
	Macro    string `json:"macro"`
	Iface    string `json:"iface"`
	Proto    string `json:"proto"`
	Source   string `json:"source"`
	Sport    string `json:"sport"`
	Dest     string `json:"dest"`
	Dport    string `json:"dport"`
	ICMPType string `json:"icmp-type"`
	Comment  string `json:"comment"`
	// Errors says what is wrong with fields. Proxmox skips a rule with errors.
	Errors map[string]string `json:"errors"`
}

// FirewallName is a security group, an IP set or an alias.
type FirewallName struct {
	Group   string `json:"group"` // of a security group
	Name    string `json:"name"`  // of the others
	CIDR    string `json:"cidr"`  // of an alias
	Comment string `json:"comment"`
}

// IPSetEntry is an address or a network in an IP set.
type IPSetEntry struct {
	CIDR    string            `json:"cidr"`
	NoMatch Int               `json:"nomatch"` // 1 when it is left out of the set
	Comment string            `json:"comment"`
	Errors  map[string]string `json:"errors"`
}

// FirewallOptions reads the settings of a firewall. For the cluster it needs Sys.Audit on /,
// for a node Sys.Audit on it, and for a guest VM.Audit. This is the same for what follows.
func (c *Client) FirewallOptions(ctx context.Context, firewall string) (FirewallOptions, error) {
	var o FirewallOptions
	err := c.do(ctx, http.MethodGet, firewall+"/options", nil, &o)
	return o, err
}

// FirewallRules lists the rules of a firewall.
func (c *Client) FirewallRules(ctx context.Context, firewall string) ([]FirewallRule, error) {
	return c.firewallRules(ctx, firewall+"/rules")
}

// SecurityGroupRules lists the rules of a security group.
func (c *Client) SecurityGroupRules(ctx context.Context, group string) ([]FirewallRule, error) {
	return c.firewallRules(ctx, ClusterFirewall+"/groups/"+url.PathEscape(group))
}

func (c *Client) firewallRules(ctx context.Context, path string) ([]FirewallRule, error) {
	var rs []FirewallRule
	err := c.do(ctx, http.MethodGet, path, nil, &rs)
	return rs, err
}

// SecurityGroups lists the cluster's security groups.
func (c *Client) SecurityGroups(ctx context.Context) ([]FirewallName, error) {
	return c.firewallNames(ctx, ClusterFirewall+"/groups")
}

// IPSets lists the IP sets of the cluster or of a guest.
func (c *Client) IPSets(ctx context.Context, firewall string) ([]FirewallName, error) {
	return c.firewallNames(ctx, firewall+"/ipset")
}

// FirewallAliases lists the names for addresses of the cluster or of a guest.
func (c *Client) FirewallAliases(ctx context.Context, firewall string) ([]FirewallName, error) {
	return c.firewallNames(ctx, firewall+"/aliases")
}

func (c *Client) firewallNames(ctx context.Context, path string) ([]FirewallName, error) {
	var ns []FirewallName
	err := c.do(ctx, http.MethodGet, path, nil, &ns)
	return ns, err
}

// IPSet lists what is in an IP set.
func (c *Client) IPSet(ctx context.Context, firewall, name string) ([]IPSetEntry, error) {
	var es []IPSetEntry
	err := c.do(ctx, http.MethodGet, firewall+"/ipset/"+url.PathEscape(name), nil, &es)
	return es, err
}

// GuestConfig is VMConfig for a VM or container; typ is "qemu" or "lxc". It needs VM.Audit.
func (c *Client) GuestConfig(ctx context.Context, node, typ string, vmid int64) (VMConfig, error) {
	var cfg VMConfig
	err := c.do(ctx, http.MethodGet, guestPath(node, typ, vmid)+"/config", nil, &cfg)
	return cfg, err
}

// SetFirewallOptions changes the settings of a firewall that aren't empty. For a VM it needs
// VM.Config.Network, like the rules.
func (c *Client) SetFirewallOptions(ctx context.Context, firewall string, o FirewallOptions) error {
	params := url.Values{}
	setIf(params, "policy_in", o.PolicyIn)
	setIf(params, "policy_out", o.PolicyOut)
	for name, v := range map[string]*Int{"enable": o.Enable, "dhcp": o.DHCP, "ndp": o.NDP} {
		if v != nil {
			params.Set(name, strconv.FormatInt(int64(*v), 10))
		}
	}
	return c.do(ctx, http.MethodPut, firewall+"/options", params, nil)
}

// AddFirewallRule adds a rule before all others.
func (c *Client) AddFirewallRule(ctx context.Context, firewall string, r FirewallRule) error {
	params := url.Values{"type": {r.Type}, "action": {r.Action}, "enable": {strconv.FormatInt(int64(r.Enable), 10)}}
	setIf(params, "proto", r.Proto)
	setIf(params, "source", r.Source)
	setIf(params, "dest", r.Dest)
	setIf(params, "dport", r.Dport)
	setIf(params, "comment", r.Comment)
	return c.do(ctx, http.MethodPost, firewall+"/rules", params, nil)
}

// DeleteFirewallRule deletes a rule that was read, unless the rules have changed since.
func (c *Client) DeleteFirewallRule(ctx context.Context, firewall string, r FirewallRule) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("%s/rules/%d", firewall, r.Pos), url.Values{"digest": {r.Digest}}, nil)
}
