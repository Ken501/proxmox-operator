package cloudinit

import (
	"fmt"
	"strings"
)

const diskRules = "/etc/udev/rules.d/60-pvekit-disks.rules"

// NameDisks returns the command that lets a VM find its disks with these serial numbers at
// /dev/disk/by-id/pvekit-<serial>, and their partitions with -part<n> after that. The names that
// udev gives them itself depend on the version of Proxmox VE and on the distribution.
//
// In bootcmd, it runs before cloud-init formats and mounts disks.
func NameDisks(serials []string) string {
	var b strings.Builder
	b.WriteString("(\ncat > " + diskRules + " <<'EOF'\n# Written by proxmox-operator\n")
	for _, s := range serials {
		fmt.Fprintf(&b, `SUBSYSTEM=="block", ENV{DEVTYPE}=="disk", KERNEL=="sd*", PROGRAM=="/usr/lib/udev/scsi_id -g -u -p 0x80 -d $devnode", RESULT=="SQEMU_QEMU_HARDDISK_%[1]s", ENV{PVEKIT_DISK}="%[1]s", SYMLINK+="disk/by-id/pvekit-%[1]s"`+"\n", s)
	}
	// Two rules, since udev looks at ENV before it imports.
	b.WriteString(`SUBSYSTEM=="block", ENV{DEVTYPE}=="partition", KERNEL=="sd*", IMPORT{parent}="PVEKIT_DISK"
SUBSYSTEM=="block", ENV{DEVTYPE}=="partition", KERNEL=="sd*", ENV{PVEKIT_DISK}=="?*", SYMLINK+="disk/by-id/pvekit-$env{PVEKIT_DISK}-part%n"
EOF
udevadm control --reload
udevadm trigger --action=change --subsystem-match=block --sysname-match='sd*'
udevadm settle --timeout=30
)`)
	return b.String()
}
