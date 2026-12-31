// Package controller holds the operator's reconcilers.
package controller

import (
	"context"
	"net/url"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// ProxmoxAPI is the part of the Proxmox client the reconcilers use. Tests replace it
// with a fake.
type ProxmoxAPI interface {
	Resources(ctx context.Context, typ proxmox.ResourceType) ([]proxmox.Resource, error)
	Storages(ctx context.Context) ([]proxmox.Storage, error)

	PCIMappings(ctx context.Context) ([]proxmox.PCIMapping, error)

	NextID(ctx context.Context) (int, error)
	VMIDFree(ctx context.Context, vmid int) (bool, error)
	VMConfig(ctx context.Context, node string, vmid int) (proxmox.VMConfig, error)
	VMStatus(ctx context.Context, node string, vmid int) (proxmox.VMStatus, error)
	UpdateVMConfig(ctx context.Context, node string, vmid int, params url.Values) (string, error)
	CloneVM(ctx context.Context, node string, vmid int, opts proxmox.CloneOptions) (string, error)
	ResizeDisk(ctx context.Context, node string, vmid int, disk, size string) (string, error)
	StartVM(ctx context.Context, node string, vmid int) (string, error)
	StopVM(ctx context.Context, node string, vmid int) (string, error)
	ShutdownVM(ctx context.Context, node string, vmid int, timeout time.Duration) (string, error)
	DeleteVM(ctx context.Context, node string, vmid int) (string, error)
	GuestNetworkInterfaces(ctx context.Context, node string, vmid int) ([]proxmox.GuestInterface, error)
	GuestFile(ctx context.Context, node string, vmid int, path string) (string, error)
	GuestMountPoints(ctx context.Context, node string, vmid int) ([]string, error)
	GuestHostName(ctx context.Context, node string, vmid int) (string, error)

	DownloadImage(ctx context.Context, node, storage string, d proxmox.Download) (string, error)
	CreateVMFromImage(ctx context.Context, node string, o proxmox.ImageOptions) (string, error)
	ConvertToTemplate(ctx context.Context, node string, vmid int) (string, error)

	FirewallOptions(ctx context.Context, firewall string) (proxmox.FirewallOptions, error)
	SetFirewallOptions(ctx context.Context, firewall string, o proxmox.FirewallOptions) error
	FirewallRules(ctx context.Context, firewall string) ([]proxmox.FirewallRule, error)
	AddFirewallRule(ctx context.Context, firewall string, r proxmox.FirewallRule) error
	DeleteFirewallRule(ctx context.Context, firewall string, r proxmox.FirewallRule) error

	VMDisks(ctx context.Context, node, storage string, vmid int) ([]proxmox.Volume, error)
	UploadISO(ctx context.Context, node, storage, filename string, data []byte) (string, error)
	DeleteVolume(ctx context.Context, node, storage, volid string) (string, error)

	TaskStatus(ctx context.Context, upid string) (proxmox.TaskStatus, error)
	WaitTask(ctx context.Context, upid string, timeout time.Duration) error
}
