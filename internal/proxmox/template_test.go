package proxmox

import (
	"context"
	"testing"
)

func TestTemplateFromImage(t *testing.T) {
	c, reqs := recordingClient(t, func(request) (int, string) {
		return 200, `{"data":"UPID:pve1:00000001:00000000:00000000:x:0:test@pve!t:"}`
	})
	ctx := context.Background()
	if upid, err := c.DownloadImage(ctx, "pve1", "images", Download{URL: "https://images.example.com/a.img", Filename: "a.qcow2", Algorithm: "sha256", Checksum: "ab12"}); err != nil || upid == "" {
		t.Errorf("DownloadImage = %q, %v", upid, err)
	}
	if upid, err := c.CreateVMFromImage(ctx, "pve1", ImageOptions{VMID: 9000, Name: "ubuntu", Pool: "operator", Storage: "local-lvm", Image: "images:import/a.qcow2", CPUType: "host"}); err != nil || upid == "" {
		t.Errorf("CreateVMFromImage = %q, %v", upid, err)
	}
	if upid, err := c.ConvertToTemplate(ctx, "pve1", 9000); err != nil || upid == "" {
		t.Errorf("ConvertToTemplate = %q, %v", upid, err)
	}
	if len(*reqs) != 3 {
		t.Fatalf("%d requests, want 3", len(*reqs))
	}
	for i, want := range []struct {
		path   string
		params map[string]string
	}{
		{"/api2/json/nodes/pve1/storage/images/download-url", map[string]string{"content": "import", "checksum": "ab12", "checksum-algorithm": "sha256", "verify-certificates": "1"}},
		{"/api2/json/nodes/pve1/qemu", map[string]string{"vmid": "9000", "pool": "operator", "cpu": "host", "scsi0": "local-lvm:0,import-from=images:import/a.qcow2,discard=on,iothread=1"}},
		{"/api2/json/nodes/pve1/qemu/9000/template", nil},
	} {
		got := (*reqs)[i]
		if got.method != "POST" || got.path != want.path {
			t.Errorf("request %d = %s %s, want POST %s", i, got.method, got.path, want.path)
		}
		for k, v := range want.params {
			if got.form.Get(k) != v {
				t.Errorf("request %d: %s = %q, want %q", i, k, got.form.Get(k), v)
			}
		}
	}

	// A name must not smuggle in options of the disk
	if _, err := c.CreateVMFromImage(ctx, "pve1", ImageOptions{Storage: "local-lvm", Image: "images:import/a.qcow2,backup=0"}); err == nil || len(*reqs) != 3 {
		t.Errorf("an image with a comma: err = %v, %d requests", err, len(*reqs))
	}
}
