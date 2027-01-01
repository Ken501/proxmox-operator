// Package cloudinit renders the cloud-init NoCloud data of a VM and packs it into an
// ISO image.
package cloudinit

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Header starts every cloud-config document.
const Header = "#cloud-config"

// File is an entry of cloud-config's write_files.
type File struct {
	Path        string
	Content     string
	Permissions string
}

// Input is what the operator adds to the user's cloud-config.
type Input struct {
	// Hostname of the VM.
	Hostname string
	// User renames the image's default user when set.
	User string
	// NoUsers makes no users, not even the image's default user, unless UserData names some.
	NoUsers bool
	// SSHAuthorizedKeys are added to the default user.
	SSHAuthorizedKeys []string
	// UserData is the user's cloud-config document, or "".
	UserData string
	// Packages are appended to packages.
	Packages []string
	// WriteFiles are appended to write_files.
	WriteFiles []File
	// BootCmdFirst are put at the start of bootcmd, which runs early in every boot.
	BootCmdFirst []string
	// RunCmdFirst are put at the start of runcmd, before the user's commands.
	RunCmdFirst []string
	// RunCmd are appended to runcmd, so they run after the user's commands.
	RunCmd []string
}

// UserData merges in into the user's cloud-config. The user's document keeps its
// formatting and comments; the operator sets hostname, preserve_hostname and user,
// appends to ssh_authorized_keys, packages, write_files and runcmd, and puts
// BootCmdFirst and RunCmdFirst at the start of bootcmd and runcmd.
func UserData(in Input) ([]byte, error) {
	root, err := parseMapping(in.UserData)
	if err != nil {
		return nil, err
	}
	if in.User != "" && (hasKey(root, "user") || hasKey(root, "users")) {
		return nil, errors.New("userData sets user or users, and so does spec.user; set the user in one place")
	}

	setKey(root, "hostname", scalar(in.Hostname))
	setKey(root, "preserve_hostname", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "false"})
	if in.User != "" {
		setKey(root, "user", mapping("name", scalar(in.User)))
	}
	if in.NoUsers && !hasKey(root, "user") && !hasKey(root, "users") {
		setKey(root, "users", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle})
	}
	for _, k := range in.SSHAuthorizedKeys {
		if err := appendTo(root, "ssh_authorized_keys", scalar(k)); err != nil {
			return nil, err
		}
	}
	for _, pkg := range in.Packages {
		if err := appendTo(root, "packages", scalar(pkg)); err != nil {
			return nil, err
		}
	}
	for key, commands := range map[string][]string{"bootcmd": in.BootCmdFirst, "runcmd": in.RunCmdFirst} {
		for _, c := range slices.Backward(commands) {
			if err := prependTo(root, key, scalar(c)); err != nil {
				return nil, err
			}
		}
	}
	for _, f := range in.WriteFiles {
		file := mapping("path", scalar(f.Path), "content", literal(f.Content))
		if f.Permissions != "" {
			file.Content = append(file.Content, scalar("permissions"), quoted(f.Permissions))
		}
		if err := appendTo(root, "write_files", file); err != nil {
			return nil, err
		}
	}
	for _, c := range in.RunCmd {
		if err := appendTo(root, "runcmd", scalar(c)); err != nil {
			return nil, err
		}
	}

	var out bytes.Buffer
	out.WriteString(Header + "\n")
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// MetaData returns the NoCloud meta-data of a VM. instance-id changes with every VM,
// so cloud-init runs its first-boot steps once per VM.
func MetaData(instanceID, hostname string) []byte {
	return fmt.Appendf(nil, "instance-id: %s\nlocal-hostname: %s\n", instanceID, hostname)
}

// parseMapping parses a cloud-config document into its top-level mapping. The
// #cloud-config header is dropped; UserData writes it again.
func parseMapping(doc string) (*yaml.Node, error) {
	doc = strings.TrimPrefix(strings.TrimLeft(doc, " \t\r\n"), Header)
	if strings.TrimSpace(doc) == "" {
		return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, nil
	}
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(doc), &n); err != nil {
		return nil, fmt.Errorf("userData is not valid YAML: %w", err)
	}
	if n.Kind == 0 {
		return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, nil
	}
	if n.Kind != yaml.DocumentNode || len(n.Content) != 1 || n.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("userData must be a YAML mapping")
	}
	return n.Content[0], nil
}

// ValidateUserData checks that doc parses as a cloud-config mapping and doesn't set
// the user when user is set. What it has for the keys in lists must be lists: UserData adds to them.
func ValidateUserData(doc, user string, lists ...string) error {
	root, err := parseMapping(doc)
	if err != nil {
		return err
	}
	if user != "" && (hasKey(root, "user") || hasKey(root, "users")) {
		return errors.New("userData sets user or users, and so does spec.user; set the user in one place")
	}
	for _, key := range lists {
		if _, err := listAt(root, key); err != nil {
			return err
		}
	}
	return nil
}

func hasKey(m *yaml.Node, key string) bool {
	return valueOf(m, key) != nil
}

// valueOf returns the value of key. Of a key that is there twice, cloud-init takes the last one.
func valueOf(m *yaml.Node, key string) *yaml.Node {
	for i := len(m.Content) - 2; i >= 0; i -= 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// setKey sets key to value, replacing any value the user set.
func setKey(m *yaml.Node, key string, value *yaml.Node) {
	for i := len(m.Content) - 2; i >= 0; i -= 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = value
			return
		}
	}
	m.Content = append(m.Content, scalar(key), value)
}

// listAt returns the sequence at key, or nil when there is none yet: the key is missing or has no value.
func listAt(m *yaml.Node, key string) (*yaml.Node, error) {
	switch v := valueOf(m, key); {
	case v == nil || v.Kind == yaml.ScalarNode && v.Tag == "!!null":
		return nil, nil
	case v.Kind == yaml.SequenceNode:
		return v, nil
	case v.Kind == yaml.AliasNode && v.Alias.Kind == yaml.SequenceNode:
		// A copy: what is added belongs to this key only.
		return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: slices.Clone(v.Alias.Content)}, nil
	}
	return nil, fmt.Errorf("userData's %s must be a list", key)
}

// appendTo appends item to the sequence at key, creating it when missing.
func appendTo(m *yaml.Node, key string, item *yaml.Node) error {
	seq, err := listAt(m, key)
	if err != nil {
		return err
	}
	if seq == nil {
		seq = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	}
	seq.Content = append(seq.Content, item)
	setKey(m, key, seq)
	return nil
}

// prependTo puts item first in the sequence at key, creating it when missing.
func prependTo(m *yaml.Node, key string, item *yaml.Node) error {
	if err := appendTo(m, key, item); err != nil {
		return err
	}
	seq := valueOf(m, key)
	seq.Content = append([]*yaml.Node{item}, seq.Content[:len(seq.Content)-1]...)
	return nil
}

func scalar(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func quoted(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v, Style: yaml.SingleQuotedStyle}
}

func literal(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v, Style: yaml.LiteralStyle}
}

func mapping(kv ...any) *yaml.Node {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i+1 < len(kv); i += 2 {
		m.Content = append(m.Content, scalar(kv[i].(string)), kv[i+1].(*yaml.Node))
	}
	return m
}

// NameByAddress returns the command that names a VM after the address of the network interface with
// the MAC address mac: pattern, in which placeholder stands for the address. It prefers IPv4, and
// waits up to 15 seconds for it. Dots and colons become dashes.
func NameByAddress(mac, pattern, placeholder string) string {
	return fmt.Sprintf(`(
addr=
for n in $(seq 30); do
  for d in /sys/class/net/*; do
    [ "$(cat "$d/address" 2>/dev/null)" = "%s" ] || continue
    addr=$(ip -o -4 addr show dev "${d##*/}" scope global | awk '{sub("/.*", "", $4); print $4; exit}')
    [ -n "$addr" ] || [ "$n" -le 15 ] || addr=$(ip -o -6 addr show dev "${d##*/}" scope global | awk '{sub("/.*", "", $4); print $4; exit}')
    [ -z "$addr" ] || break 2
  done
  sleep 1
done
addr=$(echo "$addr" | sed 's/[:.]/-/g; s/-*$//')
[ -z "$addr" ] || hostnamectl set-hostname "%s"
)`, strings.ToLower(mac), strings.ReplaceAll(pattern, placeholder, "${addr}"))
}
