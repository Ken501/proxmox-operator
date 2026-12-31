package cloudinit

import (
	"strings"
	"testing"
)

func TestAnnounceHostKey(t *testing.T) {
	f := AnnounceHostKey("web-7xk2p")
	if !strings.HasPrefix(f.Path, "/var/lib/cloud/scripts/per-boot/") || f.Permissions != "0755" || !strings.HasPrefix(f.Content, "#!/bin/sh\n") {
		t.Errorf("cloud-init doesn't run %s (%s) at each start", f.Path, f.Permissions)
	}
	if strings.Contains(f.Content, "%!") || !strings.Contains(f.Content, "/run/pvekit/web-7xk2p/$key") {
		t.Errorf("script:\n%s", f.Content)
	}
}

func TestAnnouncedHostKey(t *testing.T) {
	for mount, want := range map[string]string{
		"/run/pvekit/web-1/AAAA_b+c=":  "AAAA/b+c=",
		"/run/pvekit/web-10/AAAA_b+c=": "", // of another VM: the template was made from it
		"/run/pvekit/web-1":            "",
		"/":                            "",
		"/mnt/run/pvekit/web-1/AAAA":   "",
	} {
		if got := AnnouncedHostKey("web-1", mount); got != want {
			t.Errorf("AnnouncedHostKey(%q) = %q, want %q", mount, got, want)
		}
	}
}
