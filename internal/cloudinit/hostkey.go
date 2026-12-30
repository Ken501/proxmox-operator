package cloudinit

import (
	"fmt"
	"strings"
)

// announceDir is where a VM mounts its announcements.
const announceDir = "/run/pvekit/"

// AnnounceHostKey returns a script for each start of a VM whose guest agent may not read files: the
// agent is limited by SELinux, or in /etc/sysconfig/qemu-ga. The script announces the VM's public
// SSH host key as the name of a mount point, since every agent may list those. Only root can mount
// there, and root could replace the key as well.
//
// The agent leaves out bind mounts and file systems in memory, so it takes a small file system of its
// own. Its SELinux label lets the agent go on freezing the disks for backups.
func AnnounceHostKey(instanceID string) File {
	return File{Path: "/var/lib/cloud/scripts/per-boot/pvekit-host-key", Permissions: "0755", Content: fmt.Sprintf(`#!/bin/sh
# Tells the Proxmox operator this VM's public SSH host key, through the names of mount points.
[ -e /sys/fs/selinux/enforce ] || [ -e /etc/sysconfig/qemu-ga ] || exit 0
[ -e /var/lib/cloud/instances/%[1]s/sem/config_ssh ] || exit 0
for type in ed25519 ecdsa; do
  key=$(cut -d' ' -f2 /etc/ssh/ssh_host_${type}_key.pub 2>/dev/null | tr / _)
  [ -n "$key" ] && break
done
[ -n "$key" ] || exit 0
dir=%[2]s%[1]s/$key
image=%[2]s%[1]s.img
! grep -q " %[2]s%[1]s/" /proc/mounts || exit 0
options=loop,ro,nosuid,nodev,noexec
[ ! -e /sys/fs/selinux/enforce ] || options=$options,context=system_u:object_r:root_t:s0
mkdir -p "$dir" && truncate -s 1M "$image" && mkfs.ext4 -q "$image" && mount -o "$options" "$image" "$dir"
`, instanceID, announceDir)}
}

// AnnouncedHostKey returns the base64 text of the public key that a VM announces with a mount point,
// or "" when it's another mount point.
func AnnouncedHostKey(instanceID, mountPoint string) string {
	key, ok := strings.CutPrefix(mountPoint, announceDir+instanceID+"/")
	if !ok {
		return ""
	}
	return strings.ReplaceAll(key, "_", "/")
}
