package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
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
}

// FirewallRule is a rule of a firewall. The first one that fits decides.
type FirewallRule struct {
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
