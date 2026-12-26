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
}

// StorageContent lists the volumes of a content type ("iso", "images"…) on a
// node's storage.
func (c *Client) StorageContent(ctx context.Context, node, storage, content string) ([]Volume, error) {
	var vs []Volume
	err := c.do(ctx, http.MethodGet, storagePath(node, storage, "/content"), url.Values{"content": {content}}, &vs)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(path), &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", form.FormDataContentType())
	var upid string
	err = c.send(req, path, &upid)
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
