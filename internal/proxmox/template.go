package proxmox

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Download is a disk image that Proxmox fetches by itself.
type Download struct {
	URL string
	// Filename on the storage. Proxmox only takes .qcow2, .raw, .vmdk and .ova.
	Filename string
	// Algorithm and Checksum: Proxmox deletes the file and fails when they don't match.
	Algorithm, Checksum string
}

// DownloadImage makes a node download a disk image to a storage with the content type
// "import", and returns the task. It needs Sys.AccessNetwork on the node.
func (c *Client) DownloadImage(ctx context.Context, node, storage string, d Download) (string, error) {
	var upid string
	err := c.do(ctx, http.MethodPost, storagePath(node, storage, "/download-url"), url.Values{
		"content":             {"import"},
		"url":                 {d.URL},
		"filename":            {d.Filename},
		"checksum":            {d.Checksum},
		"checksum-algorithm":  {d.Algorithm},
		"verify-certificates": {"1"},
	}, &upid)
	return upid, err
}

// ImageOptions describe a VM that is made from a disk image.
type ImageOptions struct {
	VMID              int
	Name, Description string
	Pool, Tags        string
	// Storage for the disk, and Image, the volume with the disk image.
	Storage, Image string
	// CPUType is empty for the default of Proxmox.
	CPUType string
}

// CreateVMFromImage starts creating a VM whose boot disk is a copy of a disk image, and returns
// the task. The VM has what cloud images expect: a VirtIO SCSI disk, a serial console and the
// QEMU guest agent.
func (c *Client) CreateVMFromImage(ctx context.Context, node string, o ImageOptions) (string, error) {
	if strings.ContainsAny(o.Storage+o.Image, ", ") {
		return "", fmt.Errorf("proxmox: %q or %q can't be a disk's source", o.Storage, o.Image)
	}
	params := url.Values{
		"vmid":    {strconv.Itoa(o.VMID)},
		"name":    {o.Name},
		"ostype":  {"l26"},
		"cores":   {"1"},
		"memory":  {"1024"},
		"agent":   {"enabled=1"},
		"scsihw":  {"virtio-scsi-single"},
		"scsi0":   {o.Storage + ":0,import-from=" + o.Image + ",discard=on,iothread=1"},
		"boot":    {"order=scsi0"},
		"serial0": {"socket"},
		"vga":     {"serial0"},
	}
	setIf(params, "cpu", o.CPUType)
	setIf(params, "description", o.Description)
	setIf(params, "pool", o.Pool)
	setIf(params, "tags", o.Tags)
	var upid string
	err := c.do(ctx, http.MethodPost, "/nodes/"+url.PathEscape(node)+"/qemu", params, &upid)
	return upid, err
}

// ConvertToTemplate turns a stopped VM into a template, and returns the task.
func (c *Client) ConvertToTemplate(ctx context.Context, node string, vmid int) (string, error) {
	var upid *string
	err := c.do(ctx, http.MethodPost, vmPath(node, vmid, "/template"), nil, &upid)
	if upid == nil {
		return "", err
	}
	return *upid, err
}
