package cloudinit

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestPrepareUserData(t *testing.T) {
	type doc struct {
		Users      []any    `yaml:"users"`
		Packages   []string `yaml:"packages"`
		RunCmd     []string `yaml:"runcmd"`
		WriteFiles []struct {
			Path, Content string
		} `yaml:"write_files"`
	}
	parse := func(in string) (string, doc) {
		t.Helper()
		out, err := PrepareUserData("tpl", in)
		if err != nil {
			t.Fatal(err)
		}
		var d doc
		if err := yaml.Unmarshal(out, &d); err != nil {
			t.Fatal(err)
		}
		return string(out), d
	}
	text, d := parse("#cloud-config\npackages: [nginx]\nruncmd:\n  - my-command\n")
	if d.Users == nil || len(d.Users) != 0 {
		t.Errorf("the image's default user would stay in the template:\n%s", text)
	}
	if len(d.Packages) != 2 || d.Packages[1] != "qemu-guest-agent" {
		t.Errorf("packages = %q", d.Packages)
	}
	if n := len(d.RunCmd); n < 3 || d.RunCmd[0] != "set -e" || !strings.Contains(d.RunCmd[1], finishPath) || d.RunCmd[n-1] != "my-command" {
		t.Errorf("runcmd = %q, want the clean-up started before the user's commands, which may stop the rest", d.RunCmd)
	}
	if len(d.WriteFiles) != 1 || d.WriteFiles[0].Path != finishPath || !strings.HasPrefix(d.WriteFiles[0].Content, "#!/bin/sh\n") {
		t.Errorf("write_files = %+v", d.WriteFiles)
	}
	// The operator waits for these.
	for _, s := range []string{"set-hostname " + PreparedName + "\n", "set-hostname " + PrepareFailedName + "\n", "> " + PrepareErrorFile + " "} {
		if !strings.Contains(d.WriteFiles[0].Content, s) {
			t.Errorf("the script lacks %q", s)
		}
	}
	if text, _ := parse("#cloud-config\nusers: [default]\n"); !strings.Contains(text, "users: [default]") {
		t.Errorf("the user's own users are gone:\n%s", text)
	}
	if _, err := PrepareUserData("tpl", "#cloud-config\n- a\n"); err == nil {
		t.Error("a list isn't a cloud-config")
	}
}
