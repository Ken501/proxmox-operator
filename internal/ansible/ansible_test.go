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

func TestParseResults(t *testing.T) {
	got := ParseResults("a ok\nb failed Install a package\n\nc unreachable\n")
	want := map[string]HostResult{"a": {Result: ResultOK}, "b": {Result: ResultFailed, Task: "Install a package"}, "c": {Result: ResultUnreachable}}
	if !maps.Equal(got, want) {
		t.Errorf("results = %v, want %v", got, want)
	}
}
