package cloudinit

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestUserData(t *testing.T) {
	got, err := UserData(Input{
		Hostname:          "web-7xk2p",
		User:              "ops",
		SSHAuthorizedKeys: []string{"ssh-ed25519 AAAA one", "ssh-ed25519 AAAA two"},
		UserData: `#cloud-config
# a comment that survives
packages: [nginx]
hostname: overridden
ssh_authorized_keys:
  - ssh-ed25519 AAAA existing
write_files:
  - path: /etc/motd
    permissions: 0644
    content: hello
runcmd:
  - echo first
`,
		WriteFiles: []File{{Path: "/etc/join.yaml", Content: "a: b\n", Permissions: "0600"}},
		RunCmd:     []string{"echo last"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := string(got)
	if !strings.HasPrefix(out, Header+"\n") || strings.Count(out, Header) != 1 {
		t.Errorf("want exactly one %s header at the top:\n%s", Header, out)
	}
	for _, want := range []string{"# a comment that survives", "permissions: 0644", "packages: [nginx]"} {
		if !strings.Contains(out, want) {
			t.Errorf("the user's %q was not kept verbatim:\n%s", want, out)
		}
	}

	var doc struct {
		Hostname          string                `yaml:"hostname"`
		PreserveHostname  bool                  `yaml:"preserve_hostname"`
		User              struct{ Name string } `yaml:"user"`
		SSHAuthorizedKeys []string              `yaml:"ssh_authorized_keys"`
		WriteFiles        []struct {
			Path, Content, Permissions string
		} `yaml:"write_files"`
		RunCmd []string `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal(got, &doc); err != nil {
		t.Fatalf("output is not YAML: %v\n%s", err, out)
	}
	if doc.Hostname != "web-7xk2p" || doc.PreserveHostname || doc.User.Name != "ops" {
		t.Errorf("hostname/preserve_hostname/user = %q/%v/%q", doc.Hostname, doc.PreserveHostname, doc.User.Name)
	}
	if strings.Join(doc.SSHAuthorizedKeys, ",") != "ssh-ed25519 AAAA existing,ssh-ed25519 AAAA one,ssh-ed25519 AAAA two" {
		t.Errorf("ssh_authorized_keys = %v", doc.SSHAuthorizedKeys)
	}
	if len(doc.WriteFiles) != 2 || doc.WriteFiles[1].Path != "/etc/join.yaml" || doc.WriteFiles[1].Content != "a: b\n" || doc.WriteFiles[1].Permissions != "0600" {
		t.Errorf("write_files = %+v", doc.WriteFiles)
	}
	if strings.Join(doc.RunCmd, ",") != "echo first,echo last" {
		t.Errorf("runcmd = %v, want the operator's commands last", doc.RunCmd)
	}
}

func TestUserDataPackagesAndFirstCommands(t *testing.T) {
	got, err := UserData(Input{
		Hostname:    "vm-1",
		UserData:    "#cloud-config\npackages: [nginx]\nruncmd:\n  - echo user\n",
		Packages:    []string{"qemu-guest-agent"},
		RunCmdFirst: []string{"systemctl start qemu-guest-agent"},
		RunCmd:      []string{"echo last"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Packages []string `yaml:"packages"`
		RunCmd   []string `yaml:"runcmd"`
	}
	if err := yaml.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	if strings.Join(doc.Packages, ",") != "nginx,qemu-guest-agent" {
		t.Errorf("packages = %v", doc.Packages)
	}
	if strings.Join(doc.RunCmd, ",") != "systemctl start qemu-guest-agent,echo user,echo last" {
		t.Errorf("runcmd = %v, want the agent first and the operator's last command last", doc.RunCmd)
	}

	// Without a runcmd of the user's, the first commands start one.
	got, err = UserData(Input{Hostname: "vm-1", RunCmdFirst: []string{"a", "b"}})
	if err != nil || !strings.Contains(string(got), "runcmd:\n  - a\n  - b\n") {
		t.Errorf("UserData = %q, %v", got, err)
	}
}

func TestUserDataEmpty(t *testing.T) {
	got, err := UserData(Input{Hostname: "vm-1"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "#cloud-config\nhostname: vm-1\npreserve_hostname: false\n"; string(got) != want {
		t.Errorf("UserData = %q, want %q", got, want)
	}
}

func TestUserDataErrors(t *testing.T) {
	tests := []struct {
		name    string
		in      Input
		wantErr string
	}{
		{"user set twice", Input{User: "ops", UserData: "#cloud-config\nusers: [default]\n"}, "set the user in one place"},
		{"not YAML", Input{UserData: "#cloud-config\npackages: [nginx\n"}, "not valid YAML"},
		{"not a mapping", Input{UserData: "#cloud-config\n- a\n"}, "must be a YAML mapping"},
		{"bootcmd not a list", Input{UserData: "#cloud-config\nbootcmd: echo\n", BootCmdFirst: []string{"x"}}, "bootcmd must be a list"},
		{"runcmd not a list", Input{UserData: "#cloud-config\nruncmd: echo\n", RunCmd: []string{"x"}}, "runcmd must be a list"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := UserData(tt.in)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("UserData error = %v, want %q", err, tt.wantErr)
			}
			if verr := ValidateUserData(tt.in.UserData, tt.in.User, "bootcmd", "runcmd"); verr == nil {
				t.Errorf("ValidateUserData accepted what UserData rejects")
			}
		})
	}
}

// Lists of the user's that are empty, an alias or there twice.
func TestUserDataUnusualLists(t *testing.T) {
	for name, tt := range map[string]struct{ doc, packages, other string }{
		"no value":       {"packages:\nother: [a]\n", "agent", "a"},
		"null":           {"packages: ~\nother: [a]\n", "agent", "a"},
		"empty":          {"packages: []\nother: [a]\n", "agent", "a"},
		"an alias":       {"other: &more [a, b]\npackages: *more\n", "a,b,agent", "a,b"},
		"there is a tag": {"packages: !!seq [a]\nother: [b]\n", "a,agent", "b"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateUserData(Header+"\n"+tt.doc, "", "packages"); err != nil {
				t.Error(err)
			}
			got, err := UserData(Input{Hostname: "vm-1", UserData: Header + "\n" + tt.doc, Packages: []string{"agent"}})
			if err != nil {
				t.Fatal(err)
			}
			var doc struct{ Packages, Other []string }
			if err := yaml.Unmarshal(got, &doc); err != nil {
				t.Fatal(err)
			}
			if p, o := strings.Join(doc.Packages, ","), strings.Join(doc.Other, ","); p != tt.packages || o != tt.other {
				t.Errorf("packages = %s, other = %s, want %s and %s", p, o, tt.packages, tt.other)
			}
		})
	}
	// cloud-init takes the last of two keys, so that one must have the operator's part.
	got, err := UserData(Input{Hostname: "vm-1", UserData: Header + "\npackages: [a]\npackages: [b]\nhostname: x\nhostname: y\n", Packages: []string{"agent"}})
	if want := "packages: [a]\npackages: [b, agent]\nhostname: x\nhostname: vm-1\n"; err != nil || !strings.Contains(string(got), want) {
		t.Errorf("UserData = %q, %v; want %q in it", got, err, want)
	}
}

func TestMetaData(t *testing.T) {
	if got, want := string(MetaData("id-1", "vm-1")), "instance-id: id-1\nlocal-hostname: vm-1\n"; got != want {
		t.Errorf("MetaData = %q, want %q", got, want)
	}
}

// The rules themselves were tested with the official images of six distributions.
func TestNameDisks(t *testing.T) {
	got, err := UserData(Input{Hostname: "vm-1", UserData: "bootcmd: [echo first]", BootCmdFirst: []string{NameDisks([]string{"data", "logs"}), "b"}})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		BootCmd []string `yaml:"bootcmd"`
	}
	if err := yaml.Unmarshal(got, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.BootCmd) != 3 || doc.BootCmd[1] != "b" || doc.BootCmd[2] != "echo first" {
		t.Fatalf("bootcmd = %q", doc.BootCmd)
	}
	for _, want := range []string{
		`RESULT=="SQEMU_QEMU_HARDDISK_data", ENV{PVEKIT_DISK}="data", SYMLINK+="disk/by-id/pvekit-data"` + "\n",
		`RESULT=="SQEMU_QEMU_HARDDISK_logs", ENV{PVEKIT_DISK}="logs", SYMLINK+="disk/by-id/pvekit-logs"` + "\n",
	} {
		if !strings.Contains(doc.BootCmd[0], want) {
			t.Errorf("want %s in:\n%s", want, doc.BootCmd[0])
		}
	}
}
