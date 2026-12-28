package cloudinit

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The command runs in a real shell, with stand-ins for ip and hostnamectl.
func TestNameByAddress(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /sys/class/net")
	}
	mac, err := os.ReadFile("/sys/class/net/lo/address")
	if err != nil {
		t.Skip(err)
	}
	for _, tt := range []struct{ name, v4, v6, mac, pattern, want string }{
		{name: "v4", v4: "192.0.2.15", v6: "2001:db8::15", pattern: "{ip}-worker-7xk2p", want: "192-0-2-15-worker-7xk2p"},
		{name: "v6", v6: "2001:db8::15", pattern: "w-{ip}", want: "w-2001-db8--15"},
		{name: "v6 that ends with colons", v6: "2001:db8::", pattern: "{ip}-w", want: "2001-db8-w"},
		{name: "twice", v4: "192.0.2.15", pattern: "{ip}x{ip}", want: "192-0-2-15x192-0-2-15"},
		{name: "none", pattern: "{ip}-w"},
		{name: "another interface", v4: "192.0.2.15", mac: "BC:24:11:00:00:01", pattern: "{ip}-w"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for file, script := range map[string]string{
				"ip":          `case "$*" in *-4*) a="` + tt.v4 + `" ;; *) a="` + tt.v6 + `" ;; esac; [ -z "$a" ] || { echo "1: lo    inet $a/24 brd x scope global lo"; echo "1: lo    inet 198.51.100.1/24 scope global lo"; }`,
				"hostnamectl": `echo "$2" > "` + dir + `/name"`,
				"sleep":       "",
			} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			address := strings.ToUpper(strings.TrimSpace(string(mac)))
			if tt.mac != "" {
				address = tt.mac
			}
			cmd := exec.Command("sh", "-c", NameByAddress(address, tt.pattern, "{ip}")+"\necho next")
			cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != "next\n" {
				t.Errorf("%v: %s", err, out)
			}
			got, _ := os.ReadFile(filepath.Join(dir, "name"))
			if strings.TrimSpace(string(got)) != tt.want {
				t.Errorf("name = %q, want %q", got, tt.want)
			}
		})
	}
}
