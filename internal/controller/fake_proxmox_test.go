package controller

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// fakeProxmox is an in-memory Proxmox cluster. It behaves like the real API where the
// operator depends on it: clones run until completeClones, a clone joins its pool
// only when it finishes, and VMs outside a pool are invisible to the token.
type fakeProxmox struct {
	fakeFirewalls
	disks     int  // disks made by UpdateVMConfig
	baseInUse bool // deleting a template fails: it has linked clones
	mu        sync.Mutex
	// before runs before each call is answered, with mu held.
	before   func(call string)
	nodes    []proxmox.Resource
	storages []proxmox.Storage
	mappings []proxmox.PCIMapping
	vms      map[int]*fakeVM
	// extra are listed as they are, for example containers.
	extra []proxmox.Resource
	isos  map[string][]byte // node/volid → content
	tasks map[string]proxmox.TaskStatus
	// err fails every call; cloneErr fails clones; agentErr fails guest agent calls.
	err, cloneErr, agentErr error
	hostName                func(vmid int, name string) (string, error) // changes the host name that guest agents report
	guestIPs                []string                                    // when set, what the guest agent of every VM reports
	badNode                 string                                      // when set, cloneErr only fails clones to this node
	leftover                int                                         // a free VMID that clones fail with: an old disk image is left
	staleStorage            bool                                        // nodes don't see the disks of VMs yet
	disksErr                error                                       // fails listing the disks of VMs
	// agentDown makes guest agents not answer, as before they are installed.
	agentDown bool
	// guestFile, when set, answers for the files of guests; without it, each VM has a host key.
	mountPoints []string                // what guests answer for their mount points
	mountsOf    func(vmid int) []string // the same for each guest, in place of mountPoints
	guestFile   func(vmid int, path string) (string, error)
	// downloadErr fails starting a download, badImage the download itself.
	downloadErr error
	badImage    bool
	// keepImages is a token that may not delete on storages.
	keepImages bool
	// slow leaves the tasks of configuration changes, resizes, power changes and
	// deletions running until completeTasks. Their effects show at once.
	onStop  func(vmid int) // called before a VM is stopped
	oldList bool           // Resources shows running VMs as stopped
	slow    bool
	// slowDisks keeps VMs until completeDestroys, and fails to destroy a second one
	// meanwhile, like Ceph. busyDisks fails destroying VMs in any case.
	slowDisks, busyDisks bool
	destroying           map[int]string        // VMID → task
	onWait               func(d time.Duration) // called when a task still runs after waiting for d
	// importExit, when set, is the exit status of tasks that import an image. They leave no VM.
	importExit string
	// startExit, when set, runs with the task that starts a VM and returns its exit status.
	startExit func(vmid int) string
	// updateErr fails configuration changes after making them, like a request that
	// timed out.
	updateErr error
	// hangs is an online node whose VMs can't be read.
	hangs string
	// instantClone finishes clones immediately.
	instantClone bool
	calls        []string
	nextTask     int
	ran          map[int]bool // VMIDs of VMs that ran
}

type fakeVM struct {
	nameless int // how often it is still listed without its name
	unlisted int // how often it is still listed as a VM instead of a template
	mistaken int // how often it is still listed as running, like the VM that had its VMID before
	vmid     int
	node     string
	pool     string
	running  bool
	template bool
	haState  string
	// hidden VMs exist but the token can't see them, like VMs of other users.
	hidden bool
	// clonePool is the pool a clone in flight joins when it finishes.
	clonePool string
	cloneTask string
	cloneOf   int // the template of a clone in flight
	cfg       proxmox.VMConfig
}

func (v *fakeVM) visible() bool { return !v.hidden && (v.template || v.pool != "") }

// newFakeProxmox returns three online nodes, a template named ubuntu-24.04 on pve1
// (9000) and pve2 (9001), and the storages local (iso) and local-lvm (images).
func newFakeProxmox() *fakeProxmox {
	f := &fakeProxmox{
		nodes: []proxmox.Resource{
			{ID: "node/pve1", Type: "node", Node: "pve1", Status: "online", MaxMem: 32 << 30, Mem: 8 << 30},
			{ID: "node/pve2", Type: "node", Node: "pve2", Status: "online", MaxMem: 32 << 30, Mem: 4 << 30},
			{ID: "node/pve3", Type: "node", Node: "pve3", Status: "online", MaxMem: 32 << 30, Mem: 16 << 30},
		},
		storages: []proxmox.Storage{
			{Storage: "local", Type: "dir", Content: "iso,vztmpl,backup"},
			{Storage: "local-lvm", Type: "lvmthin", Content: "images,rootdir"},
		},
		mappings: []proxmox.PCIMapping{{ID: "gpu", Map: []string{
			"node=pve1,path=0000:01:00,id=10de:1234", "node=pve2,path=0000:01:00,id=10de:1234", "node=pve3,path=0000:01:00,id=10de:1234",
		}}},
		vms:   map[int]*fakeVM{},
		isos:  map[string][]byte{},
		tasks: map[string]proxmox.TaskStatus{},
		extra: []proxmox.Resource{{ID: "lxc/101", Type: "lxc", Node: "pve3", VMID: 101, Name: "other"}},
	}
	for vmid, node := range map[int]string{9000: "pve1", 9001: "pve2"} {
		f.vms[vmid] = f.template(vmid, node)
	}
	f.vms[100] = &fakeVM{vmid: 100, node: "pve1", pool: "other", cfg: proxmox.VMConfig{"name": "ubuntu-24.04"}}
	return f
}

// template returns a template called ubuntu-24.04.
func (*fakeProxmox) template(vmid int, node string) *fakeVM {
	return &fakeVM{vmid: vmid, node: node, template: true, cfg: proxmox.VMConfig{
		"name":     "ubuntu-24.04",
		"template": "1",
		"cores":    "1",
		"memory":   "1024",
		"scsi0":    fmt.Sprintf("local-lvm:base-%d-disk-0,size=3584M", vmid),
		"ide2":     fmt.Sprintf("local-lvm:vm-%d-cloudinit,media=cdrom", vmid),
		"boot":     "order=scsi0;ide2;net0",
		"net0":     "virtio=BC:24:11:00:00:01,bridge=vmbr0,tag=70",
		"agent":    "enabled=1",
	}}
}

func (f *fakeProxmox) call(format string, args ...any) error {
	c := fmt.Sprintf(format, args...)
	f.calls = append(f.calls, c)
	if f.before != nil {
		f.before(c)
	}
	return f.err
}

// task records a task that finished successfully.
func (f *fakeProxmox) task(kind string, node string) string {
	f.nextTask++
	upid := fmt.Sprintf("UPID:%s:%08X:00000000:00000000:%s:0:test@pve!t:", node, f.nextTask, kind)
	f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: "OK"}
	if f.slow && kind != "imgcopy" {
		f.tasks[upid] = proxmox.TaskStatus{Status: "running"}
	}
	return upid
}

// completeTasks finishes every running task with exit status exit.
func (f *fakeProxmox) completeTasks(exit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for upid, ts := range f.tasks {
		if !ts.Done() {
			f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: exit}
			for id, v := range f.vms {
				if v.cloneTask == upid && v.cfg["lock"] == "clone" && exit != "OK" {
					delete(f.vms, id) // Proxmox removes what it has cloned so far
				}
			}
		}
	}
}

// count returns how many calls start with prefix.
func (f *fakeProxmox) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func notFound(what string) error {
	return &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: what + " does not exist"}
}

// vm returns a VM the token may act on.
func (f *fakeProxmox) vm(node string, vmid int) (*fakeVM, error) {
	v, ok := f.vms[vmid]
	if !ok {
		// The token's rights come from the pool, which a deleted VM is no longer in.
		return nil, &proxmox.APIError{StatusCode: http.StatusForbidden, Message: fmt.Sprintf("Permission check failed (/vms/%d, VM.Audit)", vmid)}
	}
	if v.node != node {
		return nil, notFound(fmt.Sprintf("Configuration file 'nodes/%s/qemu-server/%d.conf'", node, vmid))
	}
	if !v.visible() {
		return nil, &proxmox.APIError{StatusCode: http.StatusForbidden, Message: "Permission check failed"}
	}
	return v, nil
}

func (f *fakeProxmox) Resources(_ context.Context, typ proxmox.ResourceType) ([]proxmox.Resource, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("Resources %s", typ); err != nil {
		return nil, err
	}
	switch typ {
	case proxmox.ResourceNode:
		return slices.Clone(f.nodes), nil
	case proxmox.ResourceVM:
		var out []proxmox.Resource
		for _, id := range slices.Sorted(maps.Keys(f.vms)) {
			v := f.vms[id]
			if !v.visible() {
				continue
			}
			status := "stopped"
			if v.running && !f.oldList {
				status = "running"
			}
			if v.mistaken > 0 {
				v.mistaken--
				status = "running"
			}
			tpl := proxmox.Int(0)
			if v.unlisted > 0 { // as Proxmox lists new templates
				v.unlisted--
			} else if v.template {
				tpl = 1
			}
			name := v.cfg["name"]
			if v.nameless > 0 { // as Proxmox lists new VMs
				v.nameless--
				name = ""
			}
			out = append(out, proxmox.Resource{ID: fmt.Sprintf("qemu/%d", id), Type: "qemu", Node: v.node, VMID: proxmox.Int(id), HAState: v.haState,
				Name: name, Template: tpl, Pool: v.pool, Status: status, Tags: v.cfg["tags"]})
		}
		return append(out, f.extra...), nil
	}
	return nil, nil
}

func (f *fakeProxmox) Storages(context.Context) ([]proxmox.Storage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("Storages"); err != nil {
		return nil, err
	}
	return slices.Clone(f.storages), nil
}

func (f *fakeProxmox) PCIMappings(context.Context) ([]proxmox.PCIMapping, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.mappings), f.call("PCIMappings")
}

// gpus counts the devices of the mapping gpu that running VMs on a node have, also those of
// other users.
func (f *fakeProxmox) gpus(node string) (n int) {
	for _, v := range f.vms {
		for i := 0; v.running && v.node == node && i < 16; i++ {
			if strings.HasPrefix(v.cfg[fmt.Sprintf("hostpci%d", i)], "mapping=gpu") {
				n++
			}
		}
	}
	return n
}

func (f *fakeProxmox) NextID(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := 100
	for f.vms[id] != nil {
		id++
	}
	return id, f.call("NextID")
}

func (f *fakeProxmox) VMIDFree(_ context.Context, vmid int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.vms[vmid] == nil, f.call("VMIDFree %d", vmid)
}

func (f *fakeProxmox) VMConfig(_ context.Context, node string, vmid int) (proxmox.VMConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("VMConfig %d", vmid); err != nil {
		return nil, err
	}
	if !online(f.nodes, node) {
		return nil, &proxmox.APIError{Method: "GET", Path: "/nodes/" + node, StatusCode: 595, Message: "No route to host"}
	}
	if node == f.hangs {
		return nil, &proxmox.APIError{Method: "GET", Path: "/nodes/" + node, StatusCode: 596, Message: "Connection timed out"}
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return nil, err
	}
	return maps.Clone(v.cfg), nil
}

func (f *fakeProxmox) VMStatus(_ context.Context, node string, vmid int) (proxmox.VMStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("VMStatus %d", vmid); err != nil {
		return proxmox.VMStatus{}, err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return proxmox.VMStatus{}, err
	}
	if v.running {
		return proxmox.VMStatus{Status: "running"}, nil
	}
	return proxmox.VMStatus{Status: "stopped"}, nil
}

var newDisk = regexp.MustCompile(`^([^:,]+):([0-9]+)(,.*)?$`)

func (f *fakeProxmox) UpdateVMConfig(_ context.Context, node string, vmid int, params url.Values) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("UpdateVMConfig %d %s", vmid, params.Encode()); err != nil {
		return "", err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return "", err
	}
	for k := range params {
		if k == "delete" {
			continue
		}
		val := params.Get(k)
		// Like Proxmox, give a network device without a MAC address a new one.
		if strings.HasPrefix(k, "net") && !strings.Contains(strings.SplitN(val, ",", 2)[0], "=") {
			model, rest, _ := strings.Cut(val, ",")
			val = fmt.Sprintf("%s=BC:24:11:00:%02X:%02X,%s", model, vmid/256%256, vmid%256, rest)
		}
		// Like Proxmox, make a new disk for "storage:size", every time.
		if m := newDisk.FindStringSubmatch(val); m != nil && isDiskKey(k) {
			f.disks++
			val = fmt.Sprintf("%s:vm-%d-disk-%d%s,size=%sG", m[1], vmid, f.disks, m[3], m[2])
		}
		v.cfg[k] = val
	}
	for _, k := range strings.Split(params.Get("delete"), ",") {
		delete(v.cfg, k)
	}
	if f.updateErr != nil {
		return "", f.updateErr
	}
	return f.task("qmconfig", node), nil
}

func (f *fakeProxmox) CloneVM(_ context.Context, node string, vmid int, opts proxmox.CloneOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("CloneVM %d -> %d on %s", vmid, opts.NewID, opts.Target); err != nil {
		return "", err
	}
	if f.cloneErr != nil && (f.badNode == "" || f.badNode == opts.Target) {
		return "", f.cloneErr
	}
	tpl, err := f.vm(node, vmid)
	if err != nil {
		return "", err
	}
	if f.leftover == opts.NewID && f.leftover != 0 {
		upid := f.task("qmclone", node)
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: fmt.Sprintf("clone failed: disk image 'vm-%d-cloudinit.qcow2' already exists", opts.NewID)}
		return upid, nil
	}
	if f.vms[opts.NewID] != nil {
		return "", &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: fmt.Sprintf("VM %d already exists", opts.NewID)}
	}
	target := node
	if opts.Target != "" {
		target = opts.Target
	}
	cfg := maps.Clone(tpl.cfg)
	delete(cfg, "template")
	cfg["name"], cfg["description"], cfg["lock"] = opts.Name, opts.Description, "clone"
	cfg["scsi0"] = strings.Replace(cfg["scsi0"], fmt.Sprintf("base-%d", vmid), fmt.Sprintf("vm-%d", opts.NewID), 1)
	if opts.Linked {
		cfg["scsi0"] = strings.Replace(tpl.cfg["scsi0"], ",", fmt.Sprintf("/vm-%d-disk-0,", opts.NewID), 1)
	}
	cfg["ide2"] = fmt.Sprintf("%s:vm-%d-cloudinit,media=cdrom", opts.Storage, opts.NewID)
	upid := f.task("qmclone", node)
	f.tasks[upid] = proxmox.TaskStatus{Status: "running"}
	f.vms[opts.NewID] = &fakeVM{vmid: opts.NewID, node: target, clonePool: opts.Pool, cloneTask: upid, cloneOf: vmid, cfg: cfg}
	maps.DeleteFunc(f.firewalls, func(path string, _ *fakeFirewall) bool { // it goes with the VM that had it
		return strings.HasSuffix(path, fmt.Sprintf("/qemu/%d/firewall", opts.NewID))
	})
	if f.ran[opts.NewID] {
		f.vms[opts.NewID].mistaken = 3
		delete(f.ran, opts.NewID)
	}
	if f.instantClone {
		f.finishClone(f.vms[opts.NewID])
	}
	return upid, nil
}

// completeClones finishes every clone in flight.
func (f *fakeProxmox) completeClones() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, v := range f.vms {
		if v.cfg["lock"] == "clone" {
			f.finishClone(v)
		}
	}
}

func (f *fakeProxmox) finishClone(v *fakeVM) {
	delete(v.cfg, "lock")
	v.pool = v.clonePool
	f.tasks[v.cloneTask] = proxmox.TaskStatus{Status: "stopped", ExitStatus: "OK"}
}

func (f *fakeProxmox) ResizeDisk(_ context.Context, node string, vmid int, disk, size string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ResizeDisk %d %s %s", vmid, disk, size); err != nil {
		return "", err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return "", err
	}
	opts := strings.Split(v.cfg[disk], ",")
	for i, o := range opts {
		if strings.HasPrefix(o, "size=") {
			opts[i] = "size=" + size
		}
	}
	v.cfg[disk] = strings.Join(opts, ",")
	return f.task("resize", node), nil
}

func (f *fakeProxmox) StartVM(_ context.Context, node string, vmid int) (string, error) {
	return f.power(node, vmid, true)
}

func (f *fakeProxmox) ShutdownVM(ctx context.Context, node string, vmid int, _ time.Duration) (string, error) {
	f.mu.Lock()
	err := f.call("Shutdown %d", vmid)
	f.mu.Unlock()
	if err != nil {
		return "", err
	}
	return f.StopVM(ctx, node, vmid)
}

func (f *fakeProxmox) StopVM(_ context.Context, node string, vmid int) (string, error) {
	if f.onStop != nil {
		f.onStop(vmid)
	}
	return f.power(node, vmid, false)
}

// startsRunning returns the VMID when a call starts a VM that runs already, otherwise 0.
func (f *fakeProxmox) startsRunning(call string) (vmid int) {
	if n, _ := fmt.Sscanf(call, "Power %d", &vmid); n == 1 && strings.HasSuffix(call, " true") && f.vms[vmid] != nil && f.vms[vmid].running {
		return vmid
	}
	return 0
}

func (f *fakeProxmox) power(node string, vmid int, on bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("Power %d %v", vmid, on); err != nil {
		return "", err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return "", err
	}
	if on && v.running {
		upid := f.task("qmstart", node)
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: fmt.Sprintf("VM %d already running", vmid)}
		return upid, nil
	}
	v.running = on
	if f.ran == nil {
		f.ran = map[int]bool{}
	}
	f.ran[vmid] = true
	upid := f.task("qmstart", node)
	if on && f.gpus(node) > 0 && f.gpus(node) > f.mappings[0].DevicesOn(node) {
		v.running = false
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: "PCI device '0000:01:00.0' already in use by VMID '77'"}
	}
	if on && f.startExit != nil {
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: f.startExit(vmid)}
	}
	return upid, nil
}

func (f *fakeProxmox) DeleteVM(_ context.Context, node string, vmid int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("DeleteVM %d", vmid); err != nil {
		return "", err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return "", err
	}
	if v.running {
		return "", errors.New("VM is running")
	}
	upid := f.task("qmdestroy", node)
	linked, cloning := false, false
	for _, other := range f.vms {
		linked = linked || other != v && strings.Contains(other.cfg["scsi0"], fmt.Sprintf(":base-%d-disk-0/", vmid))
		cloning = cloning || other.cfg["lock"] == "clone" && other.cloneOf == vmid
	}
	switch {
	case cloning:
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: fmt.Sprintf("can't lock file '/var/lock/qemu-server/lock-%d.conf' - got timeout", vmid)}
	case f.baseInUse || linked:
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: fmt.Sprintf("base volume 'local-lvm:base-%d-disk-0' is still in use by linked cloned", vmid)}
	case f.busyDisks || len(f.destroying) > 0:
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: "rbd error: rbd: listing images failed: (2) No such file or directory"}
	case f.slowDisks:
		f.tasks[upid] = proxmox.TaskStatus{Status: "running"}
		f.destroying = map[int]string{vmid: upid}
	default:
		delete(f.vms, vmid)
	}
	return upid, nil
}

// completeDestroys finishes destroying a VM on slow disks.
func (f *fakeProxmox) completeDestroys() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for vmid, upid := range f.destroying {
		delete(f.vms, vmid)
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: "OK"}
	}
	f.destroying = nil
}

func (f *fakeProxmox) GuestNetworkInterfaces(_ context.Context, node string, vmid int) ([]proxmox.GuestInterface, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("GuestNetworkInterfaces %d", vmid); err != nil {
		return nil, err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return nil, err
	}
	if f.agentErr != nil {
		return nil, f.agentErr
	}
	if !v.running || f.agentDown {
		return nil, &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "QEMU guest agent is not running"}
	}
	if f.guestIPs != nil {
		var ips []proxmox.GuestIP
		for _, a := range f.guestIPs {
			ips = append(ips, proxmox.GuestIP{Address: a})
		}
		return []proxmox.GuestInterface{{Name: "eth0", HardwareAddress: macOf(v.cfg["net0"]), IPAddresses: ips}}, nil
	}
	return []proxmox.GuestInterface{
		{Name: "lo", HardwareAddress: "00:00:00:00:00:00", IPAddresses: []proxmox.GuestIP{{Address: "127.0.0.1", Type: "ipv4"}, {Address: "::1", Type: "ipv6"}}},
		{Name: "eth0", HardwareAddress: strings.ToLower(macOf(v.cfg["net0"])), IPAddresses: []proxmox.GuestIP{
			{Address: "fe80::be24:11ff:fe00:1", Type: "ipv6"},
			{Address: fmt.Sprintf("2001:db8::%x", vmid), Type: "ipv6"},
			{Address: fmt.Sprintf("10.0.%d.%d", vmid/256%256, vmid%256), Type: "ipv4"},
		}},
		{Name: "cni0", HardwareAddress: "aa:bb:cc:dd:ee:ff", IPAddresses: []proxmox.GuestIP{{Address: "10.244.0.1", Type: "ipv4"}}},
	}, nil
}

func (f *fakeProxmox) GuestFile(_ context.Context, node string, vmid int, path string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("GuestFile %d %s", vmid, path); err != nil {
		return "", err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return "", err
	}
	if !v.running || f.agentDown {
		return "", &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "QEMU guest agent is not running"}
	}
	if f.guestFile != nil {
		return f.guestFile(vmid, path)
	}
	switch path {
	case hostKeysMarker(nameFromISO(v.cfg["ide2"])):
		return "", nil
	case hostKeyFiles[0]:
		return testHostKey(vmid) + " root@template\n", nil
	}
	return "", missingFile(path)
}

func (f *fakeProxmox) GuestMountPoints(_ context.Context, node string, vmid int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("GuestMountPoints %d", vmid); err != nil {
		return nil, err
	}
	if _, err := f.vm(node, vmid); err != nil {
		return nil, err
	}
	if f.mountsOf != nil {
		return f.mountsOf(vmid), nil
	}
	return f.mountPoints, nil
}

// missingFile is what Proxmox answers for a file that the guest doesn't have.
func missingFile(path string) error {
	return &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: fmt.Sprintf("Agent error: failed to open file '%s' (mode: 'r'): No such file or directory", path)}
}

// testHostKey returns an SSH public key that differs from VM to VM.
func testHostKey(vmid int) string {
	key := append([]byte{0, 0, 0, 11}, "ssh-ed25519"...)
	key = append(key, 0, 0, 0, 32)
	key = append(key, fmt.Sprintf("%032d", vmid)...)
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(key)
}

// GuestHostName answers like a VM that has named itself after its address, if it was told to.
func (f *fakeProxmox) GuestHostName(_ context.Context, node string, vmid int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("GuestHostName %d", vmid); err != nil {
		return "", err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return "", err
	}
	name := nameFromISO(v.cfg["ide2"])
	if pattern := namePattern(v.cfg); pattern != "" {
		name = withIP(pattern, fmt.Sprintf("10.0.%d.%d", vmid/256%256, vmid%256))
	}
	if f.hostName != nil {
		return f.hostName(vmid, name)
	}
	return name, nil
}

func (f *fakeProxmox) VMDisks(_ context.Context, node, storage string, vmid int) ([]proxmox.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("VMDisks %s %s %d", node, storage, vmid); err != nil {
		return nil, err
	}
	v, err := f.vm(node, vmid)
	if err != nil || f.disksErr != nil {
		return nil, errors.Join(err, f.disksErr)
	}
	var out []proxmox.Volume
	for _, disk := range ownDisks(v.cfg, vmid)[storage] {
		if !f.staleStorage {
			out = append(out, proxmox.Volume{VolID: disk, Content: "images"})
		}
	}
	return out, nil
}

func (f *fakeProxmox) UploadISO(_ context.Context, node, storage, filename string, data []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("UploadISO %s %s %s", node, storage, filename); err != nil {
		return "", err
	}
	f.isos[node+"/"+storage+":iso/"+filename] = data
	return f.task("imgcopy", node), nil
}

func (f *fakeProxmox) DownloadImage(_ context.Context, node, storage string, d proxmox.Download) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("DownloadImage %s %s:import/%s", node, storage, d.Filename); err != nil {
		return "", err
	}
	if f.downloadErr != nil {
		return "", f.downloadErr
	}
	upid := f.task("download", node)
	if f.badImage {
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: "checksum mismatch: got 'a', expect 'b'"}
		return upid, nil
	}
	f.isos[node+"/"+storage+":import/"+d.Filename] = []byte(d.URL)
	return upid, nil
}

func (f *fakeProxmox) CreateVMFromImage(_ context.Context, node string, o proxmox.ImageOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("CreateVMFromImage %s %d", node, o.VMID); err != nil {
		return "", err
	}
	if _, ok := f.isos[node+"/"+o.Image]; !ok {
		return "", notFound("volume " + o.Image)
	}
	if f.vms[o.VMID] != nil {
		return "", &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: fmt.Sprintf("VM %d already exists", o.VMID)}
	}
	if f.importExit != "" {
		upid := f.task("qmcreate", node)
		f.tasks[upid] = proxmox.TaskStatus{Status: "stopped", ExitStatus: f.importExit}
		return upid, nil
	}
	f.vms[o.VMID] = &fakeVM{vmid: o.VMID, node: node, pool: o.Pool, nameless: 8, cfg: proxmox.VMConfig{
		"name": o.Name, "description": o.Description, "scsi0": fmt.Sprintf("%s:vm-%d-disk-0,size=3584M", o.Storage, o.VMID), "agent": "enabled=1", "cpu": o.CPUType, "boot": "order=scsi0",
	}}
	return f.task("qmcreate", node), nil
}

func (f *fakeProxmox) ConvertToTemplate(_ context.Context, node string, vmid int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("ConvertToTemplate %d", vmid); err != nil {
		return "", err
	}
	v, err := f.vm(node, vmid)
	if err != nil {
		return "", err
	}
	if v.template {
		return "", &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "you can't convert a template to a template"}
	}
	v.template, v.cfg["template"], v.unlisted = true, "1", 3
	v.cfg["scsi0"] = strings.Replace(v.cfg["scsi0"], fmt.Sprintf(":vm-%d-", vmid), fmt.Sprintf(":base-%d-", vmid), 1)
	return f.task("qmtemplate", node), nil
}

func (f *fakeProxmox) DeleteVolume(_ context.Context, node, storage, volid string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call("DeleteVolume %s %s", node, volid); err != nil {
		return "", err
	}
	if f.keepImages {
		return "", &proxmox.APIError{StatusCode: http.StatusForbidden, Message: "Permission check failed (/storage/" + storage + ", Datastore.Allocate)"}
	}
	if _, ok := f.isos[node+"/"+volid]; !ok {
		return "", notFound("volume " + volid)
	}
	delete(f.isos, node+"/"+volid)
	return "", nil
}

func (f *fakeProxmox) TaskStatus(_ context.Context, upid string) (proxmox.TaskStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ts, ok := f.tasks[upid]
	if !ok {
		return ts, notFound("task " + upid)
	}
	return ts, nil
}

func (f *fakeProxmox) WaitTask(ctx context.Context, upid string, d time.Duration) error {
	if upid == "" {
		return nil
	}
	ts, err := f.TaskStatus(ctx, upid)
	if err != nil {
		return err
	}
	if !ts.Done() {
		if f.onWait != nil {
			f.onWait(d)
		}
		return fmt.Errorf("waiting for task %s: %w", upid, context.DeadlineExceeded)
	}
	return ts.Err()
}

// clones counts the clones started.
func (f *fakeProxmox) clones() int { return f.count("CloneVM") }
