package ui

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

const (
	firewallRefresh = time.Minute
	maxSetEntries   = 500
)

// Firewall is the firewall of the cluster, a node or a guest, or one of the security groups and
// IP sets. Only what belongs to it is set.
type Firewall struct {
	State  State  `json:"state,omitempty"` // Healthy when it filters
	Reason string `json:"reason,omitempty"`
	// In and Out are what happens to traffic that no rule is for.
	In    string `json:"in,omitempty"`
	Out   string `json:"out,omitempty"`
	Rules []Rule `json:"rules"`
	// Groups, Sets and Aliases can be used in rules.
	Groups  []FirewallName `json:"groups,omitempty"`
	Sets    []FirewallName `json:"sets,omitempty"`
	Aliases []FirewallName `json:"aliases,omitempty"`
	// Entries are the addresses of an IP set, at most maxSetEntries of Total.
	Entries []SetEntry `json:"entries,omitempty"`
	Total   int        `json:"total,omitempty"`
}

// Rule is a rule of a firewall.
type Rule struct {
	Direction string `json:"direction"` // in, out, forward, or group
	Action    string `json:"action"`    // or the name of the security group
	Match     string `json:"match"`     // what it is for; empty for everything
	Comment   string `json:"comment,omitempty"`
	State     State  `json:"state"` // Stopped when it is turned off
	Reason    string `json:"reason,omitempty"`
}

// FirewallName is something with a name that rules can use.
type FirewallName struct {
	Name    string `json:"name"`
	CIDR    string `json:"cidr,omitempty"` // of an alias
	Comment string `json:"comment,omitempty"`
}

// SetEntry is an address or network in an IP set.
type SetEntry struct {
	CIDR    string `json:"cidr"`
	Except  bool   `json:"except,omitempty"` // it isn't part of the set
	Comment string `json:"comment,omitempty"`
	Reason  string `json:"reason,omitempty"` // why Proxmox skips it
}

// serveFirewall answers with the cluster's firewall, or with that of the node, guest, security
// group or IP set in the query.
func (s *Server) serveFirewall(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	unknown := func() { http.Error(w, "the page doesn't know this", http.StatusNotFound) }
	switch {
	case q.Has("node"):
		name, m := q.Get("node"), s.current(r.Context()).Map
		if m == nil || !slices.ContainsFunc(m.Nodes, func(n Node) bool { return n.Name == name }) {
			unknown()
			return
		}
		serveKept(s, w, r, &s.firewalls, "node "+name, firewallRefresh, func(ctx context.Context) (*Firewall, error) {
			return s.nodeFirewall(ctx, name)
		})
	case q.Has("guest"):
		id, err := strconv.ParseInt(q.Get("guest"), 10, 64)
		node, typ := findGuest(s.current(r.Context()).Map, id)
		if err != nil || node == "" {
			unknown()
			return
		}
		serveKept(s, w, r, &s.firewalls, "guest "+strconv.FormatInt(id, 10)+" "+node, firewallRefresh, func(ctx context.Context) (*Firewall, error) {
			return s.guestFirewall(ctx, node, typ, id)
		})
	case q.Has("group"), q.Has("set"):
		// Only names that Proxmox listed are asked for.
		cluster, err := s.clusterFirewall(r.Context())
		kind, name := "group", q.Get("group")
		if q.Has("set") {
			kind, name = "set", q.Get("set")
		}
		if err == nil {
			known := cluster.Groups
			if kind == "set" {
				known = cluster.Sets
			}
			if !slices.ContainsFunc(known, func(n FirewallName) bool { return n.Name == name }) {
				unknown()
				return
			}
		}
		serveKept(s, w, r, &s.firewalls, kind+" "+name, firewallRefresh, func(ctx context.Context) (*Firewall, error) {
			switch {
			case err != nil:
				return nil, err
			case kind == "set":
				entries, err := s.pve.IPSet(ctx, proxmox.ClusterFirewall, name)
				return ipSet(entries), err
			}
			rs, err := s.pve.SecurityGroupRules(ctx, name)
			return &Firewall{Rules: rules(rs)}, err
		})
	default:
		serveKept(s, w, r, &s.firewalls, "cluster", firewallRefresh, s.readClusterFirewall)
	}
}

// clusterFirewall returns the cluster's firewall, which decides about all others.
func (s *Server) clusterFirewall(ctx context.Context) (*Firewall, error) {
	return readKept(ctx, s, &s.firewalls, "cluster", firewallRefresh, s.readClusterFirewall)
}

func (s *Server) readClusterFirewall(ctx context.Context) (*Firewall, error) {
	o, err := s.pve.FirewallOptions(ctx, proxmox.ClusterFirewall)
	if err != nil {
		return nil, err
	}
	rs, err := s.pve.FirewallRules(ctx, proxmox.ClusterFirewall)
	if err != nil {
		return nil, err
	}
	groups, err := s.pve.SecurityGroups(ctx)
	if err != nil {
		return nil, err
	}
	sets, err := s.pve.IPSets(ctx, proxmox.ClusterFirewall)
	if err != nil {
		return nil, err
	}
	aliases, err := s.pve.FirewallAliases(ctx, proxmox.ClusterFirewall)
	if err != nil {
		return nil, err
	}
	f := &Firewall{State: Stopped, Rules: rules(rs), Groups: names(groups), Sets: names(sets), Aliases: names(aliases)}
	if o.Enable != nil && *o.Enable != 0 {
		f.State = Healthy
	}
	f.policies(o)
	f.skipped()
	return f, nil
}

// skipped warns about rules without effect in a firewall that is on.
func (f *Firewall) skipped() {
	if f.State == Healthy && slices.ContainsFunc(f.Rules, func(r Rule) bool { return r.State == Failed }) {
		f.State, f.Reason = Warning, "Proxmox skips rules that have mistakes"
	}
}

// policies sets what happens to other traffic; these are the defaults of Proxmox.
func (f *Firewall) policies(o proxmox.FirewallOptions) {
	f.In, f.Out = cmp.Or(o.PolicyIn, "DROP"), cmp.Or(o.PolicyOut, "ACCEPT")
}

func (s *Server) nodeFirewall(ctx context.Context, node string) (*Firewall, error) {
	path := proxmox.NodeFirewall(node)
	o, err := s.pve.FirewallOptions(ctx, path)
	if err != nil {
		return nil, err
	}
	rs, err := s.pve.FirewallRules(ctx, path)
	if err != nil {
		return nil, err
	}
	f := &Firewall{State: Healthy, Rules: rules(rs)}
	cluster, err := s.clusterFirewall(ctx)
	switch {
	// Unlike the others, this one is on when nothing is set.
	case o.Enable != nil && *o.Enable == 0:
		f.State = Stopped
	case err != nil:
		f.State, f.Reason = Unknown, "whether the cluster's firewall is on can't be read"
	case cluster.State == Stopped:
		f.State, f.Reason = Stopped, "the cluster's firewall is off"
	default:
		// A node has no policies of its own.
		f.In, f.Out = cluster.In, cluster.Out
	}
	f.skipped()
	return f, nil
}

func (s *Server) guestFirewall(ctx context.Context, node, typ string, id int64) (*Firewall, error) {
	path := proxmox.GuestFirewall(node, typ, id)
	o, err := s.pve.FirewallOptions(ctx, path)
	if err != nil {
		return nil, err
	}
	rs, err := s.pve.FirewallRules(ctx, path)
	if err != nil {
		return nil, err
	}
	config, err := s.pve.GuestConfig(ctx, node, typ, id)
	if err != nil {
		return nil, err
	}
	f := &Firewall{State: Healthy, Rules: rules(rs)}
	if o.Enable == nil || *o.Enable == 0 {
		f.State = Stopped
		return f, nil
	}
	f.policies(o)
	cluster, err := s.clusterFirewall(ctx)
	open, filtered := networkCards(config)
	switch {
	case err != nil:
		f.State, f.Reason = Unknown, "it is turned on, but whether the cluster's firewall is on can't be read"
	case cluster.State == Stopped:
		f.State, f.Reason = Warning, "it is turned on, but the cluster's firewall is off, so nothing is filtered"
	case len(open) > 0 && filtered == 0:
		f.State, f.Reason = Warning, "it is turned on, but not for any network card, so nothing is filtered"
	case len(open) > 0:
		f.State, f.Reason = Warning, "it is turned on, but not for "+strings.Join(open, ", ")
	}
	f.skipped()
	return f, nil
}

// networkCards returns the cards that the firewall leaves out, and how many it filters.
func networkCards(config proxmox.VMConfig) (open []string, filtered int) {
	for _, k := range slices.Sorted(maps.Keys(config)) {
		n, isNet := strings.CutPrefix(k, "net")
		if _, err := strconv.Atoi(n); !isNet || err != nil {
			continue
		}
		if slices.Contains(strings.Split(config[k], ","), "firewall=1") {
			filtered++
		} else {
			open = append(open, k)
		}
	}
	return open, filtered
}

// findGuest returns the node of a guest on the map and what Proxmox's API calls its kind.
func findGuest(m *Map, id int64) (node, typ string) {
	if m == nil {
		return "", ""
	}
	for _, n := range m.Nodes {
		for _, g := range n.Guests {
			switch {
			case g.ID != id:
			case g.Kind == "container":
				return n.Name, "lxc"
			default:
				return n.Name, "qemu"
			}
		}
	}
	return "", ""
}

func rules(rs []proxmox.FirewallRule) []Rule {
	out := make([]Rule, 0, len(rs))
	for _, r := range rs {
		var match []string
		add := func(before, v string) {
			if v != "" {
				match = append(match, before+v)
			}
		}
		add("", r.Macro)
		add("", r.Proto)
		add("", r.ICMPType)
		add("from ", r.Source)
		add("from port ", r.Sport)
		add("to ", r.Dest)
		add("to port ", r.Dport)
		add("on ", r.Iface)
		o := Rule{Direction: r.Type, Action: r.Action, Match: strings.Join(match, " "), Comment: strings.TrimSpace(r.Comment), State: Healthy}
		switch {
		case r.Enable == 0:
			o.State = Stopped
		case len(r.Errors) > 0:
			o.State, o.Reason = Failed, "Proxmox skips it: "+problems(r.Errors)
		}
		out = append(out, o)
	}
	return out
}

func problems(errs map[string]string) string {
	var ps []string
	for _, k := range slices.Sorted(maps.Keys(errs)) {
		ps = append(ps, k+": "+strings.TrimSpace(errs[k]))
	}
	return strings.Join(ps, "; ")
}

func names(ns []proxmox.FirewallName) []FirewallName {
	out := make([]FirewallName, 0, len(ns))
	for _, n := range ns {
		out = append(out, FirewallName{Name: cmp.Or(n.Group, n.Name), CIDR: n.CIDR, Comment: strings.TrimSpace(n.Comment)})
	}
	slices.SortFunc(out, func(a, b FirewallName) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

func ipSet(es []proxmox.IPSetEntry) *Firewall {
	f := &Firewall{Rules: []Rule{}, Total: len(es)}
	for _, e := range es[:min(len(es), maxSetEntries)] {
		o := SetEntry{CIDR: e.CIDR, Except: e.NoMatch == 1, Comment: strings.TrimSpace(e.Comment)}
		if len(e.Errors) > 0 {
			o.Reason = "Proxmox skips it: " + problems(e.Errors)
		}
		f.Entries = append(f.Entries, o)
	}
	return f
}
