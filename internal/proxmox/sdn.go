package proxmox

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// SDNObject is a zone, virtual network or subnet of Proxmox's software-defined networks.
type SDNObject struct {
	// Values are in use at the moment. New objects only have a few of them, such as their name.
	Values VMConfig
	// State is new, changed or deleted when there are changes that nobody applied yet.
	State string
	// Pending are the values that will change. "deleted" means that it won't be set any more.
	Pending VMConfig
}

// UnmarshalJSON separates the values in use from the pending ones.
func (o *SDNObject) UnmarshalJSON(b []byte) error {
	if err := json.Unmarshal(b, &o.Values); err != nil {
		return err
	}
	o.State = o.Values["state"]
	if p := o.Values["pending"]; p != "" {
		// It is an object, which VMConfig kept as text.
		if err := json.Unmarshal([]byte(p), &o.Pending); err != nil {
			return err
		}
	}
	delete(o.Values, "state")
	delete(o.Values, "pending")
	return nil
}

// SDNStatus is the state of a zone, or of a virtual network in it, on one node.
type SDNStatus struct {
	Zone    string `json:"zone"`
	Vnet    string `json:"vnet"`
	Status  string `json:"status"` // available, pending, error
	Message string `json:"statusmsg"`
}

// SDNZones lists the zones, with pending changes. It leaves out those that the token may not
// see: that needs SDN.Audit. This is the same for the virtual networks.
func (c *Client) SDNZones(ctx context.Context) ([]SDNObject, error) {
	return c.sdn(ctx, "/cluster/sdn/zones")
}

// SDNVnets lists the virtual networks.
func (c *Client) SDNVnets(ctx context.Context) ([]SDNObject, error) {
	return c.sdn(ctx, "/cluster/sdn/vnets")
}

// SDNSubnets lists the subnets of a virtual network. Proxmox fails when it is about to be deleted.
func (c *Client) SDNSubnets(ctx context.Context, vnet string) ([]SDNObject, error) {
	return c.sdn(ctx, "/cluster/sdn/vnets/"+url.PathEscape(vnet)+"/subnets")
}

func (c *Client) sdn(ctx context.Context, path string) ([]SDNObject, error) {
	var os []SDNObject
	err := c.do(ctx, http.MethodGet, path, url.Values{"pending": {"1"}}, &os)
	return os, err
}

// SDNZoneStatus returns the state of the zones on a node.
func (c *Client) SDNZoneStatus(ctx context.Context, node string) ([]SDNStatus, error) {
	return c.sdnStatus(ctx, "/nodes/"+url.PathEscape(node)+"/sdn/zones")
}

// SDNVnetStatus returns the state of a zone's virtual networks on a node.
func (c *Client) SDNVnetStatus(ctx context.Context, node, zone string) ([]SDNStatus, error) {
	return c.sdnStatus(ctx, "/nodes/"+url.PathEscape(node)+"/sdn/zones/"+url.PathEscape(zone)+"/content")
}

func (c *Client) sdnStatus(ctx context.Context, path string) ([]SDNStatus, error) {
	var ss []SDNStatus
	err := c.do(ctx, http.MethodGet, path, nil, &ss)
	return ss, err
}
