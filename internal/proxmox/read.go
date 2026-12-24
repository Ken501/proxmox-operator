package proxmox

import (
	"context"
	"net/http"
	"net/url"
)

// Version returns the API's version. Every valid token may call it, so it also
// checks the URL and the token.
func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.do(ctx, http.MethodGet, "/version", nil, &v)
	return v, err
}

// Resources lists the cluster resources of a type that the token may see.
func (c *Client) Resources(ctx context.Context, typ ResourceType) ([]Resource, error) {
	var rs []Resource
	err := c.do(ctx, http.MethodGet, "/cluster/resources", url.Values{"type": {string(typ)}}, &rs)
	return rs, err
}

// Storages lists the storage definitions the token may see.
func (c *Client) Storages(ctx context.Context) ([]Storage, error) {
	var ss []Storage
	err := c.do(ctx, http.MethodGet, "/storage", nil, &ss)
	return ss, err
}
