package controller

import (
	"cmp"
	"fmt"
	"net/url"
	"slices"
	"strings"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// missingDisks returns the settings that add the extra disks a VM doesn't have yet. Proxmox makes
// a new disk for each, so a VM is only asked for those that it lacks: it knows them by their
// serial numbers.
func missingDisks(want []v1alpha1.ExtraDisk, cfg proxmox.VMConfig, storage string) url.Values {
	var have []string
	for key, value := range cfg {
		if !isDiskKey(key) {
			continue
		}
		for _, option := range strings.Split(value, ",") {
			if serial, ok := strings.CutPrefix(option, "serial="); ok {
				have = append(have, serial)
			}
		}
	}
	params, slot := url.Values{}, 0
	for _, d := range want {
		if slices.Contains(have, d.Name) {
			continue
		}
		for cfg[fmt.Sprintf("scsi%d", slot)] != "" {
			slot++
		}
		device := fmt.Sprintf("%s:%d,serial=%s", cmp.Or(d.Storage, storage), d.Size.Value()>>30, d.Name)
		if d.Discard == nil || *d.Discard {
			device += ",discard=on"
		}
		if d.SSD {
			device += ",ssd=1"
		}
		params.Set(fmt.Sprintf("scsi%d", slot), device)
		slot++
	}
	return params
}
