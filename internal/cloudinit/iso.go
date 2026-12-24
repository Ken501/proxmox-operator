package cloudinit

import (
	"bytes"
	"fmt"

	"github.com/kdomanski/iso9660"
)

// VolumeLabel is the label cloud-init's NoCloud datasource looks for.
const VolumeLabel = "cidata"

// ISO packs NoCloud data into an ISO 9660 image labelled cidata. files maps file
// names (user-data, meta-data, network-config) to their content.
func ISO(files map[string][]byte) ([]byte, error) {
	w, err := iso9660.NewWriter()
	if err != nil {
		return nil, fmt.Errorf("creating the ISO writer: %w", err)
	}
	defer func() { _ = w.Cleanup() }()

	for name, data := range files {
		if err := w.AddFile(bytes.NewReader(data), name); err != nil {
			return nil, fmt.Errorf("adding %s to the ISO: %w", name, err)
		}
	}
	var out bytes.Buffer
	if err := w.WriteTo(&out, VolumeLabel); err != nil {
		return nil, fmt.Errorf("writing the ISO: %w", err)
	}
	return out.Bytes(), nil
}
