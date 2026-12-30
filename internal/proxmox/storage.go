package proxmox

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
)

// Volume is an entry of a storage's content.
type Volume struct {
	VolID   string `json:"volid"`
	Content string `json:"content"`
	Size    Int    `json:"size"`
	// Created is in seconds since 1970, or 0 when the storage doesn't know it.
	Created Int `json:"ctime"`
	// VMID is the VM or container that a disk or backup belongs to, or 0.
	VMID Int `json:"vmid"`
}

// StorageContent lists the volumes of a content type ("iso", "images"…) on a
// node's storage, or of all types when it is empty. Proxmox leaves out what the token may not
// see: disks and backups need more than rights to read.
func (c *Client) StorageContent(ctx context.Context, node, storage, content string) ([]Volume, error) {
	var vs []Volume
	query := url.Values{}
	if content != "" {
		query.Set("content", content)
	}
	err := c.do(ctx, http.MethodGet, storagePath(node, storage, "/content"), query, &vs)
	return vs, err
}

// VMDisks lists a VM's disks on a storage, as the node sees them.
func (c *Client) VMDisks(ctx context.Context, node, storage string, vmid int) ([]Volume, error) {
	var vs []Volume
	err := c.do(ctx, http.MethodGet, storagePath(node, storage, "/content"), url.Values{"content": {"images"}, "vmid": {strconv.Itoa(vmid)}}, &vs)
	return vs, err
}

// UploadISO uploads an ISO image to a node's storage and returns the task that
// moves it into place.
func (c *Client) UploadISO(ctx context.Context, node, storage, filename string, data []byte) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("content", "iso"); err != nil {
		return "", err
	}
	part, err := form.CreateFormFile("filename", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := form.Close(); err != nil {
		return "", err
	}

	path := storagePath(node, storage, "/upload")
	var upid string
	err = c.send(ctx, func(u *url.URL) (bool, error) {
		return c.request(ctx, u, http.MethodPost, path, "", bytes.NewReader(body.Bytes()), form.FormDataContentType(), &upid)
	})
	return upid, err
}

// DeleteVolume deletes a volume, for example "local:iso/x.iso". It returns the task,
// or "" when Proxmox deleted synchronously.
func (c *Client) DeleteVolume(ctx context.Context, node, storage, volid string) (string, error) {
	var upid *string
	err := c.do(ctx, http.MethodDelete, storagePath(node, storage, "/content/"+url.PathEscape(volid)), nil, &upid)
	if upid == nil {
		return "", err
	}
	return *upid, err
}

func storagePath(node, storage, suffix string) string {
	return fmt.Sprintf("/nodes/%s/storage/%s%s", url.PathEscape(node), url.PathEscape(storage), suffix)
}
