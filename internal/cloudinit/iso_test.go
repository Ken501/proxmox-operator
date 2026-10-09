package cloudinit

import (
	"bytes"
	"io"
	"testing"

	"github.com/kdomanski/iso9660"
)

func TestISO(t *testing.T) {
	files := map[string][]byte{
		"user-data": []byte("#cloud-config\nhostname: vm-1\n"),
		"meta-data": []byte("instance-id: vm-1\n"),
	}
	data, err := ISO(files)
	if err != nil {
		t.Fatal(err)
	}

	img, err := iso9660.OpenImage(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	label, err := img.Label()
	if err != nil || label != VolumeLabel {
		t.Errorf("label = %q, %v; want %q", label, err, VolumeLabel)
	}
	root, err := img.RootDir()
	if err != nil {
		t.Fatal(err)
	}
	children, err := root.GetChildren()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]byte{}
	for _, c := range children {
		b, err := io.ReadAll(c.Reader())
		if err != nil {
			t.Fatal(err)
		}
		got[c.Name()] = b
	}
	// The image stores "user-data;1"; readers, like Linux, drop the ";1" version
	// suffix, so cloud-init finds "user-data".
	for name, want := range files {
		if b, ok := got[name]; !ok || !bytes.Equal(b, want) {
			t.Errorf("file %s = %q (present: %v), want %q; files: %v", name, b, ok, want, keys(got))
		}
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
