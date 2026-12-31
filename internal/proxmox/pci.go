package proxmox

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// PCIMapping is a PCI resource mapping: a name for the same kind of device on several nodes.
type PCIMapping struct {
	ID string `json:"id"`
	// Map has one property string per device, such as "node=pve1,path=0000:01:00,id=10de:1234".
	Map []string `json:"map"`
	// Mdev marks devices that are split into virtual ones.
	Mdev Int `json:"mdev"`
}

// PCIMappings lists the PCI resource mappings that the token may see.
func (c *Client) PCIMappings(ctx context.Context) ([]PCIMapping, error) {
	var mappings []PCIMapping
	err := c.do(ctx, http.MethodGet, "/cluster/mapping/pci", url.Values{}, &mappings)
	return mappings, err
}

// DevicesOn returns how many devices of the mapping a node has.
func (m PCIMapping) DevicesOn(node string) int {
	var paths []string
	for _, entry := range m.Map {
		var on, path string
		for part := range strings.SplitSeq(entry, ",") {
			switch key, value, _ := strings.Cut(part, "="); key {
			case "node":
				on = value
			case "path":
				path = value
			}
		}
		if on == node && path != "" && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return len(paths)
}
