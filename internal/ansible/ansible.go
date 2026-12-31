// Package ansible builds the files of an Ansible run: the inventory, the playbooks, the
// variables and the script that runs them, and reads the run's result.
package ansible

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

//go:embed files
var files embed.FS

// Paths inside the run's container.
const (
	// RunDir holds the files Files returns.
	RunDir = "/run/pvekit"
	// SSHDir holds the private key, in the file KeyFile.
	SSHDir = "/run/ssh"
	// KeyFile is the private key's file name.
	KeyFile = "id"
	// VariablesDir holds the user's secret variables, in the file VariablesFile.
	VariablesDir = "/run/variables"
	// VariablesFile is the secret variables' file name.
	VariablesFile = "variables"
	// FilesDir holds the files to copy to the hosts, named by FileName.
	FilesDir = "/run/files"
	// PasswdFile is a passwd file that names the container's UID: OpenSSH refuses to
	// run as a user it can't look up.
	PasswdFile = "passwd"
	// UID the container runs as.
	UID = 65532
)

// Host is an inventory entry.
type Host struct {
	Name    string
	Address string
	Port    int32
	Labels  string // labels of its own for the kubelet's --node-labels; they win over Join's
	NodeIP  string // the address of its Kubernetes node; empty leaves the choice to the kubelet
	// InstanceID is the cloud-init instance ID the host must have, so that a run never
	// configures another machine that has the VM's address. Empty skips the check.
	InstanceID string
	// HostKeys are the only SSH host keys that are accepted from the host. Without any, and
	// without the run's KnownHosts, any key is.
	HostKeys []string
}

// Run is what an Ansible run does.
type Run struct {
	Hosts      []Host
	User       string
	KnownHosts string
	HostFiles  []HostFile
	Playbooks  []string
	Variables  map[string]string
	Join       *Join
}

// HostFile is a file to copy to the hosts, from the file FileName returns in FilesDir.
type HostFile struct {
	Path, Owner, Group, Mode string
}

// FileName is the name in FilesDir of the run's i-th file.
func FileName(i int) string { return fmt.Sprintf("file-%d", i) }

// Join is how the hosts join a Kubernetes cluster.
type Join struct {
	APIServerEndpoint     string
	Token                 string
	CACertHashes          []string
	PackagesURL           string // the package repository of Kubernetes; {type} is deb or rpm
	PackagesKey           string // its public key; empty for the one it has
	ProxyURL              string // with its login; empty for none
	NoProxy               []string
	PauseImage            string // empty for containerd's own
	Mirrors               []Mirror
	KubernetesVersion     string // for example 1.36.4; empty for the newest
	ContainerdVersion     string // for example 2.2.1; empty for the distribution's
	InstallPackages       bool
	Labels                string // the kubelet's --node-labels
	Taints                any    // nil keeps kubeadm's default for workers: none
	IgnorePreflightErrors []string
	Agent                 *AgentJoin // joins a cluster of k3s or RKE2 instead; then the fields for packages and kubeadm are unused
}

// Agent is what runs on nodes instead of the packages of Kubernetes.
type Agent string

// The value is also the name of its files, and part of its versions.
const (
	K3s  Agent = "k3s"
	RKE2 Agent = "rke2"
)

// AgentJoin is how hosts join a cluster of k3s or RKE2.
type AgentJoin struct {
	Agent       Agent
	ServerURL   string
	Token       string // with the hash of the CA
	Version     string // for example 1.36.8+k3s1
	DownloadURL string
	Taints      []string // key=value:effect
}

// validAddress matches what the API accepts as a host's address.
var validAddress = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.:-]*[a-zA-Z0-9])?$`)

// template matches the start of an Ansible template. JSON itself never contains one.
var template = regexp.MustCompile(`\{[{%#]`)

// Files returns the run's files by name.
func Files(r Run) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, name := range []string{"run.sh", "ansible.cfg", "prepare.yaml"} {
		if err := addEmbedded(out, name); err != nil {
			return nil, err
		}
	}
	out[PasswdFile] = fmt.Appendf(nil, "root:x:0:0:root:/root:/bin/sh\npvekit:x:%d:%d:pvekit:/tmp:/bin/sh\n", UID, UID)

	hosts := map[string]any{}
	const checked = "-o StrictHostKeyChecking=yes -o UserKnownHostsFile=" + RunDir + "/known_hosts"
	sshArgs := "-o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/tmp/known_hosts"
	known := ""
	if r.KnownHosts != "" {
		sshArgs, known = checked, strings.TrimRight(r.KnownHosts, "\n")+"\n"
	}
	for _, h := range r.Hosts {
		// Ansible evaluates templates in the inventory, and a VM reports its own address.
		if !validAddress.MatchString(h.Address) {
			return nil, fmt.Errorf("host %s: %q is not an IP address or DNS name", h.Name, h.Address)
		}
		vars := map[string]any{"ansible_host": h.Address, "ansible_port": h.Port, "pvekit_host_labels": h.Labels, "pvekit_node_ip": h.NodeIP, "pvekit_instance_id": h.InstanceID}
		if len(h.HostKeys) > 0 {
			vars["ansible_ssh_common_args"] = checked
			for _, key := range h.HostKeys {
				known += knownHostsName(h) + " " + key + "\n"
			}
		}
		hosts[h.Name] = vars
	}
	if known != "" {
		out["known_hosts"] = []byte(known)
	}
	inventory := map[string]any{"all": map[string]any{
		"hosts": hosts,
		"vars": map[string]any{
			"ansible_user":                 r.User,
			"ansible_ssh_private_key_file": SSHDir + "/" + KeyFile,
			"ansible_ssh_common_args":      sshArgs,
		},
	}}
	variables := r.Variables
	if variables == nil {
		variables = map[string]string{}
	}

	docs := map[string]any{"inventory.json": inventory, "variables.json": variables}
	site := []string{"prepare.yaml"}
	if len(r.HostFiles) > 0 {
		if err := addEmbedded(out, "files.yaml"); err != nil {
			return nil, err
		}
		site = append(site, "files.yaml")
		var list []map[string]string
		for i, f := range r.HostFiles {
			list = append(list, map[string]string{"src": FilesDir + "/" + FileName(i), "path": f.Path, "owner": f.Owner, "group": f.Group, "mode": f.Mode})
		}
		docs["files.json"] = map[string]any{"pvekit_files": list}
	}
	for i, p := range r.Playbooks {
		name := fmt.Sprintf("playbook-%d.yaml", i)
		out[name] = []byte(p)
		site = append(site, name)
	}
	if r.Join != nil {
		playbook, variables := "join.yaml", joinVariables
		if r.Join.Agent != nil {
			playbook, variables = "agent.yaml", agentVariables
		}
		for _, name := range []string{playbook, "modules.yaml"} {
			if err := addEmbedded(out, name); err != nil {
				return nil, err
			}
		}
		site = append(site, playbook)
		docs["join.json"] = variables(*r.Join)
		b, err := json.Marshal(docs["join.json"])
		if err != nil {
			return nil, fmt.Errorf("join.json: %w", err)
		}
		// Nothing in it is meant to be a template, and Ansible would evaluate one.
		if template.Match(b) {
			return nil, errors.New("the settings for joining the cluster contain an Ansible template")
		}
	}
	var imports []map[string]string
	for _, name := range site {
		imports = append(imports, map[string]string{"import_playbook": name})
	}
	docs["site.yaml"] = imports // JSON is YAML
	for name, doc := range docs {
		b, err := json.Marshal(doc)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out[name] = b
	}
	return out, nil
}

// knownHostsName is how a known_hosts file names a host.
func knownHostsName(h Host) string {
	if h.Port == 0 || h.Port == 22 {
		return h.Address
	}
	return fmt.Sprintf("[%s]:%d", h.Address, h.Port)
}

// Mirror is a server that has the images of a registry.
type Mirror struct {
	Registry string // "*" for every other one
	URL      string
	CA       string // PEM; empty for the ones the host trusts
}

// mirrorsDir is where containerd looks for the mirrors of each registry.
const mirrorsDir = "/etc/containerd/certs.d/"

// mirrorFiles are the files that tell containerd about mirrors.
func mirrorFiles(mirrors []Mirror) []map[string]string {
	out := []map[string]string{}
	for _, m := range mirrors {
		dir := m.Registry
		if dir == "*" {
			dir = "_default"
		}
		dir = mirrorsDir + dir
		address := strings.TrimRight(m.URL, "/")
		toml := fmt.Sprintf("[host.%q]\n  capabilities = [\"pull\", \"resolve\"]\n", address)
		// containerd adds /v2 to an address, unless it is the complete one
		if strings.Contains(strings.SplitN(address, "://", 2)[1], "/") {
			toml += "  override_path = true\n"
		}
		if m.CA != "" {
			toml += fmt.Sprintf("  ca = %q\n", dir+"/ca.crt")
		}
		out = append(out, map[string]string{"dir": dir, "hosts": toml, "ca": m.CA})
	}
	return out
}

// aptDirect are the entries of noProxy that apt can use: hosts, not domains or networks.
func aptDirect(noProxy []string) []string {
	out := []string{}
	for _, n := range noProxy {
		if !strings.HasPrefix(n, ".") && !strings.ContainsAny(n, "/:") {
			out = append(out, n)
		}
	}
	return out
}

func joinVariables(j Join) map[string]any {
	registration := map[string]any{}
	if j.Taints != nil {
		registration["taints"] = j.Taints
	}
	if len(j.IgnorePreflightErrors) > 0 {
		registration["ignorePreflightErrors"] = j.IgnorePreflightErrors
	}
	return map[string]any{
		"pvekit_install_packages":   j.InstallPackages,
		"pvekit_packages_url":       j.PackagesURL,
		"pvekit_packages_key":       j.PackagesKey,
		"pvekit_proxy":              j.ProxyURL,
		"pvekit_no_proxy":           strings.Join(j.NoProxy, ","),
		"pvekit_apt_direct":         aptDirect(j.NoProxy),
		"pvekit_pause":              j.PauseImage,
		"pvekit_mirrors":            mirrorFiles(j.Mirrors),
		"pvekit_containerd_version": j.ContainerdVersion,
		"pvekit_kubernetes_version": j.KubernetesVersion,
		"pvekit_node_labels":        j.Labels,
		"pvekit_join": map[string]any{
			"apiVersion": "kubeadm.k8s.io/v1beta4",
			"kind":       "JoinConfiguration",
			"discovery": map[string]any{"bootstrapToken": map[string]any{
				"apiServerEndpoint": j.APIServerEndpoint,
				"token":             j.Token,
				"caCertHashes":      j.CACertHashes,
			}},
			"nodeRegistration": registration,
		},
	}
}

func addEmbedded(out map[string][]byte, name string) error {
	b, err := files.ReadFile("files/" + name)
	if err != nil {
		return err
	}
	out[name] = b
	return nil
}

// Results of a host, as run.sh reports them.
const (
	ResultOK          = "ok"
	ResultFailed      = "failed"
	ResultUnreachable = "unreachable"
)

// HostKeyTask is the task that fails when a host's SSH host key isn't a known one.
const HostKeyTask = "Check the SSH host key"

// HostResult is how a run went on one host.
type HostResult struct {
	// Result is one of the Result constants.
	Result string
	// Task is the task the host failed on, possibly cut short.
	Task string
}

// WrongHostKey reports whether the host was refused because of its SSH host key.
func (r HostResult) WrongHostKey() bool {
	// run.sh cuts long names short
	return r.Result == ResultFailed && r.Task != "" && strings.HasPrefix(HostKeyTask, r.Task)
}

// ParseResults reads the termination message run.sh leaves: each host's result.
func ParseResults(message string) map[string]HostResult {
	results := map[string]HostResult{}
	for _, line := range strings.Split(message, "\n") {
		if host, rest, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			result, task, _ := strings.Cut(rest, " ")
			results[host] = HostResult{Result: result, Task: task}
		}
	}
	return results
}
