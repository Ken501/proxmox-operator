package proxmox

import (
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// request is what the test server saw.
type request struct {
	method, path, rawPath string
	query, form           url.Values
	file                  []byte
	fileName              string
}

// recordingClient returns a client whose server records each request and answers
// with the JSON body that reply returns for it.
func recordingClient(t *testing.T, reply func(r request) (int, string)) (*Client, *[]request) {
	t.Helper()
	var reqs []request
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got := request{method: r.Method, path: r.URL.Path, rawPath: r.URL.EscapedPath(), query: r.URL.Query()}
		ct, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		switch ct {
		case "application/x-www-form-urlencoded":
			_ = r.ParseForm()
			got.form = r.PostForm
		case "multipart/form-data":
			mr := multipart.NewReader(r.Body, params["boundary"])
			got.form = url.Values{}
			for {
				part, err := mr.NextPart()
				if err != nil {
					break
				}
				b, _ := io.ReadAll(part)
				if part.FileName() != "" {
					got.file, got.fileName = b, part.FileName()
				} else {
					got.form.Set(part.FormName(), string(b))
				}
			}
		}
		reqs = append(reqs, got)
		code, body := reply(got)
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	})
	return c, &reqs
}

const upid = "UPID:pve2:0001:0002:0003:qmclone:9000:operator@pve!k8s:"

func TestCloneVM(t *testing.T) {
	c, reqs := recordingClient(t, func(request) (int, string) { return 200, `{"data":"` + upid + `"}` })
	got, err := c.CloneVM(context.Background(), "pve1", 9000, CloneOptions{
		NewID: 8001, Name: "web-x7k2p", Description: "owned", Pool: "operator", Storage: "local-lvm", Target: "pve2",
	})
	if err != nil || got != upid {
		t.Fatalf("CloneVM = %q, %v", got, err)
	}
	r := (*reqs)[0]
	want := url.Values{"newid": {"8001"}, "full": {"1"}, "name": {"web-x7k2p"}, "description": {"owned"}, "pool": {"operator"}, "storage": {"local-lvm"}, "target": {"pve2"}}
	if r.method != http.MethodPost || r.path != "/api2/json/nodes/pve1/qemu/9000/clone" || r.form.Encode() != want.Encode() {
		t.Errorf("request = %s %s %v, want POST .../nodes/pve1/qemu/9000/clone %v", r.method, r.path, r.form, want)
	}

	// Cloning on the template's own node sends no target.
	if _, err := c.CloneVM(context.Background(), "pve1", 9000, CloneOptions{NewID: 1, Name: "a", Target: "pve1"}); err != nil {
		t.Fatal(err)
	}
	if (*reqs)[1].form.Has("target") {
		t.Error("target sent for a same-node clone")
	}

	// Proxmox refuses a storage for a linked clone.
	if _, err := c.CloneVM(context.Background(), "pve1", 9000, CloneOptions{NewID: 2, Name: "a", Storage: "local-lvm", Linked: true}); err != nil {
		t.Fatal(err)
	}
	if f := (*reqs)[2].form; f.Get("full") != "0" || f.Has("storage") {
		t.Errorf("linked clone = %v, want full=0 and no storage", f)
	}
}

func TestVMCalls(t *testing.T) {
	c, reqs := recordingClient(t, func(r request) (int, string) {
		switch {
		case strings.HasSuffix(r.path, "/config") && r.method == http.MethodGet:
			return 200, `{"data":{"cores":2,"name":"web","description":"line1\nline2","net0":"virtio=AA,bridge=vmbr0"}}`
		case strings.HasSuffix(r.path, "/resize"):
			return 200, `{"data":null}`
		case r.method == http.MethodPut:
			return 200, `{"data":null}`
		default:
			return 200, `{"data":"` + upid + `"}`
		}
	})
	ctx := context.Background()

	cfg, err := c.VMConfig(ctx, "pve1", 8001)
	if err != nil || cfg["cores"] != "2" || cfg["description"] != "line1\nline2" {
		t.Errorf("VMConfig = %v, %v", cfg, err)
	}
	if task, err := c.UpdateVMConfig(ctx, "pve1", 8001, url.Values{"cores": {"4"}, "delete": {"ide2"}}); err != nil || task != upid {
		t.Fatalf("UpdateVMConfig = %q, %v; want %q", task, err, upid)
	}
	if task, err := c.ResizeDisk(ctx, "pve1", 8001, "scsi0", "32768M"); err != nil || task != "" {
		t.Errorf("ResizeDisk = %q, %v; want a synchronous resize", task, err)
	}
	for _, call := range []func(context.Context, string, int) (string, error){c.StartVM, c.StopVM, c.DeleteVM} {
		if task, err := call(ctx, "pve1", 8001); err != nil || task != upid {
			t.Errorf("power call = %q, %v", task, err)
		}
	}
	if task, err := c.ShutdownVM(ctx, "pve1", 8001, time.Minute); err != nil || task != upid {
		t.Errorf("ShutdownVM = %q, %v", task, err)
	}

	want := []string{
		"GET /api2/json/nodes/pve1/qemu/8001/config",
		"POST /api2/json/nodes/pve1/qemu/8001/config cores=4&delete=ide2",
		"PUT /api2/json/nodes/pve1/qemu/8001/resize disk=scsi0&size=32768M",
		"POST /api2/json/nodes/pve1/qemu/8001/status/start",
		"POST /api2/json/nodes/pve1/qemu/8001/status/stop",
		"DELETE /api2/json/nodes/pve1/qemu/8001 destroy-unreferenced-disks=1",
		"POST /api2/json/nodes/pve1/qemu/8001/status/shutdown forceStop=1&timeout=60",
	}
	for i, r := range *reqs {
		params := r.form
		if r.method == http.MethodDelete || r.method == http.MethodGet {
			params = r.query
		}
		got := strings.TrimSpace(r.method + " " + r.path + " " + params.Encode())
		if i >= len(want) || got != want[i] {
			t.Errorf("request %d = %q, want %q", i, got, want[i])
		}
	}
}

func TestVMIDs(t *testing.T) {
	c, _ := recordingClient(t, func(r request) (int, string) {
		if r.query.Get("vmid") == "100" {
			return 400, `{"data":null,"errors":{"vmid":"VM 100 already exists"}}`
		}
		return 200, `{"data":"8000"}`
	})
	ctx := context.Background()
	if id, err := c.NextID(ctx); err != nil || id != 8000 {
		t.Errorf("NextID = %d, %v", id, err)
	}
	if free, err := c.VMIDFree(ctx, 100); err != nil || free {
		t.Errorf("VMIDFree(100) = %v, %v; want taken", free, err)
	}
	if free, err := c.VMIDFree(ctx, 8000); err != nil || !free {
		t.Errorf("VMIDFree(8000) = %v, %v; want free", free, err)
	}
}

func TestStorageCalls(t *testing.T) {
	c, reqs := recordingClient(t, func(r request) (int, string) {
		switch r.method {
		case http.MethodGet:
			return 200, `{"data":[{"volid":"iso:iso/pvekit-a.iso","content":"iso","size":43008}]}`
		case http.MethodDelete:
			return 200, `{"data":null}`
		default:
			return 200, `{"data":"` + upid + `"}`
		}
	})
	ctx := context.Background()

	vols, err := c.StorageContent(ctx, "pve1", "iso", "iso")
	if err != nil || len(vols) != 1 || vols[0].VolID != "iso:iso/pvekit-a.iso" || vols[0].Size != 43008 {
		t.Errorf("StorageContent = %+v, %v", vols, err)
	}
	if task, err := c.UploadISO(ctx, "pve1", "iso", "pvekit-a.iso", []byte("ISO")); err != nil || task != upid {
		t.Errorf("UploadISO = %q, %v", task, err)
	}
	up := (*reqs)[1]
	if up.method != http.MethodPost || up.path != "/api2/json/nodes/pve1/storage/iso/upload" || up.form.Get("content") != "iso" || up.fileName != "pvekit-a.iso" || string(up.file) != "ISO" {
		t.Errorf("upload = %+v", up)
	}
	if _, err := c.DeleteVolume(ctx, "pve1", "iso", "iso:iso/pvekit-a.iso"); err != nil {
		t.Fatal(err)
	}
	// The volume ID's slash must reach Proxmox escaped, as one path segment.
	if del := (*reqs)[2]; del.method != http.MethodDelete || del.rawPath != "/api2/json/nodes/pve1/storage/iso/content/iso:iso%2Fpvekit-a.iso" {
		t.Errorf("delete = %s %s", del.method, del.rawPath)
	}
}

func TestTasks(t *testing.T) {
	statuses := map[string]string{
		"UPID:pve1:1:1:1:a:1:u:": `{"data":{"status":"stopped","exitstatus":"OK"}}`,
		"UPID:pve1:2:2:2:a:2:u:": `{"data":{"status":"stopped","exitstatus":"clone failed: no space left"}}`,
		"UPID:pve1:3:3:3:a:3:u:": `{"data":{"status":"running"}}`,
	}
	c, reqs := recordingClient(t, func(r request) (int, string) {
		parts := strings.Split(r.path, "/")
		return 200, statuses[parts[len(parts)-2]]
	})
	ctx := context.Background()
	if err := c.WaitTask(ctx, "UPID:pve1:1:1:1:a:1:u:", time.Second); err != nil {
		t.Errorf("WaitTask(OK) = %v", err)
	}
	if err := c.WaitTask(ctx, "UPID:pve1:2:2:2:a:2:u:", time.Second); err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Errorf("WaitTask(failed) = %v", err)
	}
	if err := c.WaitTask(ctx, "UPID:pve1:3:3:3:a:3:u:", 1500*time.Millisecond); err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Errorf("WaitTask(running) = %v, want a timeout", err)
	}
	if err := c.WaitTask(ctx, "", time.Second); err != nil {
		t.Errorf("WaitTask(\"\") = %v, want nil for synchronous calls", err)
	}
	if _, err := c.TaskStatus(ctx, "not-a-upid"); err == nil {
		t.Error("TaskStatus accepted a malformed UPID")
	}
	if p := (*reqs)[0].path; p != "/api2/json/nodes/pve1/tasks/UPID:pve1:1:1:1:a:1:u:/status" {
		t.Errorf("task path = %s", p)
	}
}

func TestIsNotFound(t *testing.T) {
	missing := &APIError{StatusCode: 500, Message: "Configuration file 'nodes/pve1/qemu-server/1.conf' does not exist"}
	if !IsNotFound(missing) || !IsNotFound(&APIError{StatusCode: 404}) {
		t.Error("IsNotFound missed a missing VM")
	}
	if IsNotFound(&APIError{StatusCode: 500, Message: "storage is full"}) || IsNotFound(io.EOF) {
		t.Error("IsNotFound matched an unrelated error")
	}
}

func TestGuestAgent(t *testing.T) {
	c, reqs := recordingClient(t, func(r request) (int, string) {
		if strings.HasSuffix(r.path, "/get-host-name") {
			return 200, `{"data":{"result":{"host-name":"web-7xk2p"}}}`
		}
		if strings.HasSuffix(r.path, "/file-read") {
			return 200, `{"data":{"content":"ssh-ed25519 AAAA root@vm\n"}}`
		}
		if strings.HasSuffix(r.path, "/8001/agent/get-fsinfo") {
			return 200, `{"data":{"result":[{"name":"loop0","mountpoint":"/run/a","type":"ext4","disk":[]},{"name":"vda1","mountpoint":"/","type":"xfs"}]}}`
		}
		return 200, `{"data":{"result":[{"name":"eth0","hardware-address":"bc:24:11:00:00:01","ip-addresses":[{"ip-address":"10.0.0.5","ip-address-type":"ipv4","prefix":24}]}]}}`
	})
	ctx := context.Background()
	ifaces, err := c.GuestNetworkInterfaces(ctx, "pve1", 8001)
	if err != nil || len(ifaces) != 1 || ifaces[0].HardwareAddress != "bc:24:11:00:00:01" || ifaces[0].IPAddresses[0].Address != "10.0.0.5" || ifaces[0].IPAddresses[0].Prefix != 24 {
		t.Errorf("GuestNetworkInterfaces = %+v, %v", ifaces, err)
	}
	if name, err := c.GuestHostName(ctx, "pve1", 8001); err != nil || name != "web-7xk2p" {
		t.Errorf("GuestHostName = %q, %v", name, err)
	}
	if text, err := c.GuestFile(ctx, "pve1", 8001, "/etc/ssh/a key.pub"); err != nil || text != "ssh-ed25519 AAAA root@vm\n" {
		t.Errorf("GuestFile = %q, %v", text, err)
	}
	if points, err := c.GuestMountPoints(ctx, "pve1", 8001); err != nil || !slices.Equal(points, []string{"/run/a", "/"}) {
		t.Errorf("GuestMountPoints = %q, %v", points, err)
	}
	if p := (*reqs)[0].path; p != "/api2/json/nodes/pve1/qemu/8001/agent/network-get-interfaces" {
		t.Errorf("path = %s", p)
	}
}

func TestIsTransient(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"none":            {nil, false},
		"request timeout": {fmt.Errorf("proxmox: PUT /x: %w", &url.Error{Op: "Put", URL: "https://pve.example.com", Err: ctx.Err()}), true},
		"deadline":        {fmt.Errorf("waiting: %w", ctx.Err()), true},
		"locked":          {TaskStatus{Status: "stopped", ExitStatus: "can't lock file '/var/lock/qemu-server/lock-100.conf' - got timeout"}.Err(), true},
		"storage timeout": {TaskStatus{Status: "stopped", ExitStatus: "start failed: rbd error: got timeout"}.Err(), true},
		"config lock":     {&APIError{StatusCode: http.StatusInternalServerError, Message: "cfs-lock 'file-user_cfg' error: got lock request timeout"}, true},
		"node hangs":      {&APIError{StatusCode: 596, Message: "Connection timed out"}, true},
		"other 500":       {&APIError{StatusCode: http.StatusInternalServerError, Message: "volume does not exist"}, false},
		"task failed":     {TaskStatus{Status: "stopped", ExitStatus: "no space left"}.Err(), false},
		"API error":       {&APIError{StatusCode: http.StatusForbidden, Message: "Permission check failed"}, false},
	} {
		if got := IsTransient(tc.err); got != tc.want {
			t.Errorf("%s: IsTransient(%v) = %v, want %v", name, tc.err, got, tc.want)
		}
	}
}
