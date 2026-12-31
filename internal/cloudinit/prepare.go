package cloudinit

import _ "embed"

// What a VM that becomes a template names itself when cloud-init is done with it.
const (
	PreparedName      = "pvekit-prepared"
	PrepareFailedName = "pvekit-failed"
	// PrepareErrorFile says why it failed.
	PrepareErrorFile = "/run/pvekit-error"
)

const finishPath = "/var/lib/cloud/pvekit-finish"

// finish waits for cloud-init, and then removes what no two VMs may share.
//
//go:embed finish.sh
var finish string

// PrepareUserData returns the cloud-config of a VM that becomes a template: the user's, and the
// script that cleans up after it. A command of the user's that fails stops the rest.
func PrepareUserData(name, userData string) ([]byte, error) {
	return UserData(Input{
		Hostname: name, UserData: userData, NoUsers: true,
		Packages:   []string{"qemu-guest-agent"},
		WriteFiles: []File{{Path: finishPath, Content: finish, Permissions: "0700"}},
		RunCmdFirst: []string{
			"set -e",
			// Beside cloud-init, since it waits for it
			"systemd-run --no-block --unit=pvekit-finish /bin/sh " + finishPath,
			// Some distributions don't have it enabled, or can't enable it since a device starts it
			"systemctl enable qemu-guest-agent || true",
			"systemctl start qemu-guest-agent",
		},
	})
}
