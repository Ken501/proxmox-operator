package ansible

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestFiles(t *testing.T) {
	files, err := Files(Run{
		Hosts:     []Host{{Name: "a", Address: "192.0.2.1", Port: 2222}},
		User:      "ubuntu",
		Playbooks: []string{"- hosts: all\n"},
		Variables: map[string]string{"greeting": `say "hi"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ansible.cfg", "inventory.json", "passwd", "playbook-0.yaml", "prepare.yaml", "run.sh", "site.yaml", "variables.json"}
	if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, want) {
		t.Errorf("files = %v, want %v", got, want)
	}
	if got := string(files["site.yaml"]); got != `[{"import_playbook":"prepare.yaml"},{"import_playbook":"playbook-0.yaml"}]` {
		t.Errorf("site.yaml = %s", got)
	}
	var inventory struct {
		All struct {
			Hosts map[string]map[string]any
			Vars  map[string]string
		}
	}
	if err := json.Unmarshal(files["inventory.json"], &inventory); err != nil {
		t.Fatal(err)
	}
	if h := inventory.All.Hosts["a"]; h["ansible_host"] != "192.0.2.1" || h["ansible_port"] != 2222.0 {
		t.Errorf("host = %v", h)
	}
	if args := inventory.All.Vars["ansible_ssh_common_args"]; !strings.Contains(args, "accept-new") {
		t.Errorf("ssh args = %s", args)
	}
}

func TestFilesChecksAddresses(t *testing.T) {
	for address, ok := range map[string]bool{
		"192.0.2.1": true, "2001:db8::1": true, "vm.example.com": true,
		"": false, "2001:db8::1%{{ 7 * 7 }}": false, "{{ 7 * 7 }}": false, "-oProxyCommand=id": false, "192.0.2.1\n": false,
	} {
		if _, err := Files(Run{Hosts: []Host{{Name: "a", Address: address, Port: 22}}}); (err == nil) != ok {
			t.Errorf("Files with the address %q: %v, want accepted: %v", address, err, ok)
		}
	}
}

func TestFilesRefusesTemplatesInJoin(t *testing.T) {
	for name, j := range map[string]Join{
		"label":    {Labels: "a={{ 7 * 7 }}"},
		"taint":    {Taints: []map[string]string{{"key": "a", "value": "{% if true %}b{% endif %}"}}},
		"endpoint": {APIServerEndpoint: "{{7*7}}:6443"},
		"comment":  {IgnorePreflightErrors: []string{"{# a #}"}},
	} {
		if _, err := Files(Run{Join: &j}); err == nil {
			t.Errorf("%s: Files accepted a template", name)
		}
	}
	if _, err := Files(Run{Join: &Join{Labels: "a=b", Taints: []map[string]string{{"key": "a"}}, APIServerEndpoint: "k8s.example.com:6443"}}); err != nil {
		t.Error(err)
	}
}

func TestFilesHostFiles(t *testing.T) {
	files, err := Files(Run{
		HostFiles: []HostFile{{Path: "/etc/a", Owner: "root", Group: "root", Mode: "0600"}},
		Playbooks: []string{"- hosts: all\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(files["site.yaml"]); got != `[{"import_playbook":"prepare.yaml"},{"import_playbook":"files.yaml"},{"import_playbook":"playbook-0.yaml"}]` {
		t.Errorf("site.yaml = %s", got)
	}
	if got := string(files["files.json"]); got != `{"pvekit_files":[{"group":"root","mode":"0600","owner":"root","path":"/etc/a","src":"/run/files/file-0"}]}` {
		t.Errorf("files.json = %s", got)
	}
}

func TestFilesKnownHostsAndJoin(t *testing.T) {
	files, err := Files(Run{KnownHosts: "a ssh-ed25519 AAAA", Join: &Join{Token: "abc.def", Labels: "x=y"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(files["known_hosts"]); got != "a ssh-ed25519 AAAA\n" {
		t.Errorf("known_hosts = %q", got)
	}
	if !strings.Contains(string(files["inventory.json"]), "StrictHostKeyChecking=yes") {
		t.Errorf("inventory = %s", files["inventory.json"])
	}
	if !strings.HasSuffix(string(files["site.yaml"]), `{"import_playbook":"join.yaml"}]`) {
		t.Errorf("site.yaml = %s", files["site.yaml"])
	}
	if !strings.Contains(string(files["join.json"]), `"token":"abc.def"`) {
		t.Errorf("join.json = %s", files["join.json"])
	}
}

func TestFilesHostKeys(t *testing.T) {
	vm := Host{Name: "vm", Address: "192.0.2.1", Port: 22, HostKeys: []string{"ssh-ed25519 AAAA", "ssh-rsa BBBB"}}
	odd := Host{Name: "odd", Address: "2001:db8::1", Port: 2222, HostKeys: []string{"ssh-ed25519 CCCC"}}
	none := Host{Name: "none", Address: "192.0.2.3", Port: 22}
	args := func(files map[string][]byte, host string) string {
		t.Helper()
		var inv struct {
			All struct {
				Hosts map[string]map[string]any
				Vars  map[string]string
			}
		}
		if err := json.Unmarshal(files["inventory.json"], &inv); err != nil {
			t.Fatal(err)
		}
		if own, ok := inv.All.Hosts[host]["ansible_ssh_common_args"].(string); ok {
			return own
		}
		return inv.All.Vars["ansible_ssh_common_args"]
	}
	const strict = "-o StrictHostKeyChecking=yes -o UserKnownHostsFile=/run/pvekit/known_hosts"

	files, err := Files(Run{Hosts: []Host{vm, odd, none}})
	if err != nil {
		t.Fatal(err)
	}
	keys := "192.0.2.1 ssh-ed25519 AAAA\n192.0.2.1 ssh-rsa BBBB\n[2001:db8::1]:2222 ssh-ed25519 CCCC\n"
	if got := string(files["known_hosts"]); got != keys {
		t.Errorf("known_hosts = %q, want %q", got, keys)
	}
	if args(files, "vm") != strict || args(files, "odd") != strict || !strings.Contains(args(files, "none"), "accept-new") {
		t.Errorf("inventory = %s", files["inventory.json"])
	}

	// With knownHosts, the hosts without known keys aren't trusted either
	if files, err = Files(Run{Hosts: []Host{vm, none}, KnownHosts: "a ssh-ed25519 DDDD\n\n"}); err != nil {
		t.Fatal(err)
	}
	if got := string(files["known_hosts"]); got != "a ssh-ed25519 DDDD\n192.0.2.1 ssh-ed25519 AAAA\n192.0.2.1 ssh-rsa BBBB\n" {
		t.Errorf("known_hosts = %q", got)
	}
	if args(files, "vm") != strict || args(files, "none") != strict {
		t.Errorf("inventory = %s", files["inventory.json"])
	}

	if files, err = Files(Run{Hosts: []Host{none}}); err != nil || files["known_hosts"] != nil {
		t.Errorf("known_hosts = %q, %v; want none", files["known_hosts"], err)
	}
}

func TestParseResults(t *testing.T) {
	got := ParseResults("a ok\nb failed Install a package\n\nc unreachable\n")
	want := map[string]HostResult{"a": {Result: ResultOK}, "b": {Result: ResultFailed, Task: "Install a package"}, "c": {Result: ResultUnreachable}}
	if !maps.Equal(got, want) {
		t.Errorf("results = %v, want %v", got, want)
	}
}

func TestWrongHostKey(t *testing.T) {
	prepare, err := files.ReadFile("files/prepare.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prepare), "- name: "+HostKeyTask+"\n") {
		t.Errorf("prepare.yaml has no task %q", HostKeyTask)
	}
	for line, want := range map[string]bool{
		"a failed " + HostKeyTask:         true,
		"a failed " + HostKeyTask[:20]:    true, // cut short by run.sh
		"a failed Check the distribution": false,
		"a failed":                        false,
		"a unreachable":                   false,
		"a ok":                            false,
	} {
		if got := ParseResults(line)["a"].WrongHostKey(); got != want {
			t.Errorf("%q: wrong host key = %t, want %t", line, got, want)
		}
	}
}

func TestPinned(t *testing.T) {
	got := joinVariables(Join{KubernetesVersion: "1.36.4"})
	if want := []string{"kubeadm=1.36.4-*", "kubelet=1.36.4-*"}; !slices.Equal(got["pvekit_kubernetes"].([]string), want) {
		t.Errorf("pvekit_kubernetes = %v, want %v", got["pvekit_kubernetes"], want)
	}
	if want := []string{"containerd", "ca-certificates", "gpg"}; !slices.Equal(got["pvekit_containerd"].([]string), want) {
		t.Errorf("pvekit_containerd = %v, want %v", got["pvekit_containerd"], want)
	}
}
