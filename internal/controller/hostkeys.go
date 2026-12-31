package controller

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// The SSH host keys of VMs. The guest agent hands them over through Proxmox, a way that nobody
// on the VMs' network can touch, so that HostConfigs can tell a VM from a machine that poses as it.

// hostKeyFiles are where OpenSSH keeps a machine's public keys, the preferred one first.
var hostKeyFiles = []string{"/etc/ssh/ssh_host_ed25519_key.pub", "/etc/ssh/ssh_host_ecdsa_key.pub", "/etc/ssh/ssh_host_rsa_key.pub"}

// hostKeyTypes are the types of key those files can hold.
var hostKeyTypes = []string{"ssh-ed25519", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521", "ssh-rsa"}

// maxHostKey is longer than any public key, 16384-bit RSA included.
const maxHostKey = 4096

// errNoHostKeys means that the VM doesn't have keys of its own yet.
var errNoHostKeys = errors.New("cloud-init hasn't made the VM's SSH host keys")

// hostKeysMarker is what cloud-init leaves in a VM when it begins to replace the host keys that came
// with the template. The path has the instance ID, so a marker in the template doesn't count.
func hostKeysMarker(instanceID string) string {
	return "/var/lib/cloud/instances/" + instanceID + "/sem/config_ssh"
}

// learnHostKeys records a Ready VM's host keys, or why they can't be known. Until one of the two
// is there, HostConfigs leave the VM alone.
func (p *pass) learnHostKeys(ctx context.Context, e *v1alpha1.VMStatus, node string, vmid int) {
	if len(e.HostKeys) > 0 {
		return
	}
	keys, err := p.hostKeys(ctx, node, vmid, initialName(*e))
	if err == nil {
		e.HostKeys, e.HostKeysMessage = keys, ""
		return
	}
	if e.HostKeysMessage != "" {
		return // it has been said; this was another try
	}
	switch {
	case proxmox.IsForbidden(err):
		e.HostKeysMessage = fmt.Sprintf("the API token can't read files through the QEMU guest agent (%v): grant VM.GuestAgent.FileRead (Proxmox VE 9) on the operator's pool", err)
	default:
		started := createdAt(*e, p.now())
		if e.StartedAt != nil {
			started = e.StartedAt.Time
		}
		if p.now().Sub(started) <= p.readyTimeout() {
			vmLog(ctx, e).V(1).Info("waiting for the VM's SSH host keys", "reason", err.Error())
			p.busy = true
			return
		}
		e.HostKeysMessage = err.Error()
		if mayNotRead(err) {
			e.HostKeysMessage = fmt.Sprintf("the VM's QEMU guest agent may not read files (%v), and the VM didn't announce its key", err)
		}
	}
	p.event(ctx, e, normal, "HostKeysUnknown", "HostConfigs accept any SSH host key from VM %s (VMID %d): %s", e.Name, vmid, e.HostKeysMessage)
}

// hostKeys asks a VM's guest agent for its public host keys. Where the agent may not read them, the
// VM announces one itself, see cloudinit.AnnounceHostKey.
func (p *pass) hostKeys(ctx context.Context, node string, vmid int, instanceID string) ([]string, error) {
	if _, err := p.Proxmox.GuestFile(ctx, node, vmid, hostKeysMarker(instanceID)); err != nil {
		if noSuchFile(err) {
			return nil, errNoHostKeys
		}
		if mayNotRead(err) {
			if key := p.announcedKey(ctx, node, vmid, instanceID); key != "" {
				return []string{key}, nil
			}
		}
		return nil, err
	}
	var keys []string
	for _, file := range hostKeyFiles {
		text, err := p.Proxmox.GuestFile(ctx, node, vmid, file)
		if noSuchFile(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if key := publicKey(text); key != "" {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, errNoHostKeys
	}
	return keys, nil
}

// announcedKey returns the host key that a VM announces, or "".
func (p *pass) announcedKey(ctx context.Context, node string, vmid int, instanceID string) string {
	points, err := p.Proxmox.GuestMountPoints(ctx, node, vmid)
	if err != nil {
		return ""
	}
	for _, point := range points {
		text := cloudinit.AnnouncedHostKey(instanceID, point)
		for _, kind := range hostKeyTypes {
			if key := publicKey(kind + " " + text); key != "" {
				return key
			}
		}
	}
	return ""
}

// mayNotRead reports whether a guest's agent isn't allowed to read files, by its settings or by SELinux.
func mayNotRead(err error) bool {
	return strings.Contains(err.Error(), "has been disabled") || strings.Contains(err.Error(), "has not been found") ||
		strings.Contains(err.Error(), "Permission denied")
}

func noSuchFile(err error) bool {
	return err != nil && strings.Contains(err.Error(), "No such file or directory")
}

// publicKey returns the key in a public key file without its comment, or "" when it isn't one. The
// guest decides what its agent answers, and the key becomes a line of a known_hosts file.
func publicKey(text string) string {
	if len(text) > maxHostKey {
		return ""
	}
	fields := strings.Fields(text)
	if len(fields) < 2 || !slices.Contains(hostKeyTypes, fields[0]) {
		return ""
	}
	// The key itself begins with its type, after four bytes with the type's length.
	raw, err := base64.StdEncoding.Strict().DecodeString(fields[1])
	if err != nil || len(raw) <= 4+len(fields[0]) || binary.BigEndian.Uint32(raw) != uint32(len(fields[0])) || string(raw[4:4+len(fields[0])]) != fields[0] { //nolint:gosec // short
		return ""
	}
	return fields[0] + " " + fields[1]
}
