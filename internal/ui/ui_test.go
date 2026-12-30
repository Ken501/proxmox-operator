package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

type fakePVE struct {
	resources []proxmox.Resource
	status    []proxmox.ClusterStatus
	err       error // of AllResources
	statusErr error
	calls     int

	ceph            proxmox.CephStatus
	cephErr, osdErr error
	osds            []proxmox.CephOSD
	pools           []proxmox.CephPool
	cephCalls       int
	cephNode        string // that OSDs and pools were asked from

	disks         []proxmox.Disk
	interfaces    []proxmox.Interface
	diskErr       error
	hardwareMu    sync.Mutex
	hardwareNodes []string // whose disks were asked for

	volumes       []proxmox.Volume
	volumesErr    error
	contentsAsked []string // node and storage of each question

	tasks    []proxmox.Task
	tasksErr error
	// Firewalls, by the path of each.
	fwOptions                   map[string]proxmox.FirewallOptions
	fwRules                     map[string][]proxmox.FirewallRule // also by the name of a security group
	fwGroups, fwSets, fwAliases []proxmox.FirewallName
	fwEntries                   []proxmox.IPSetEntry
	fwConfig                    proxmox.VMConfig
	fwErr                       map[string]error
	fwAsked                     []string
	// Software-defined networks, as Proxmox's answers.
	sdnZones, sdnVnets    string
	sdnSubnets, sdnStatus map[string]string // by network, by node or "node zone"
	sdnErr                map[string]error  // also by these
	sdnAsked              []string
	// High availability.
	ha              []proxmox.HAEntry
	haErr           error
	replications    map[string][]proxmox.ReplicationJob // by node
	replicationsErr error
	// Backups.
	jobs        []proxmox.BackupJob
	jobsErr     error
	notBackedUp []proxmox.GuestRef
	backupTasks map[string][]proxmox.Task // by node
	logs        map[string][]string       // by task; taskLog when it isn't there
	logMu       sync.Mutex
	taskLog     []string
	logErr      error
	logAsked    []string // node and task of each question

	samples  []proxmox.Sample
	usageErr error
	asked    []string // what NodeUsage and GuestUsage were asked for
}

func (f *fakePVE) CephStatus(context.Context) (proxmox.CephStatus, error) {
	f.cephCalls++
	return f.ceph, f.cephErr
}

func (f *fakePVE) CephOSDs(_ context.Context, node string) ([]proxmox.CephOSD, error) {
	f.cephNode = node
	return f.osds, f.osdErr
}

func (f *fakePVE) CephPools(context.Context, string) ([]proxmox.CephPool, error) {
	return f.pools, nil
}

func (f *fakePVE) Disks(_ context.Context, node string) ([]proxmox.Disk, error) {
	f.hardwareMu.Lock()
	defer f.hardwareMu.Unlock()
	f.hardwareNodes = append(f.hardwareNodes, node)
	return f.disks, f.diskErr
}

func (f *fakePVE) Interfaces(context.Context, string) ([]proxmox.Interface, error) {
	return f.interfaces, nil
}

func (f *fakePVE) StorageContent(_ context.Context, node, storage, content string) ([]proxmox.Volume, error) {
	f.contentsAsked = append(f.contentsAsked, node+" "+storage+content)
	return f.volumes, f.volumesErr
}

func (f *fakePVE) Tasks(context.Context) ([]proxmox.Task, error) { return f.tasks, f.tasksErr }

func (f *fakePVE) FirewallOptions(_ context.Context, fw string) (proxmox.FirewallOptions, error) {
	f.fwAsked = append(f.fwAsked, fw)
	return f.fwOptions[fw], f.fwErr[fw]
}

func (f *fakePVE) FirewallRules(_ context.Context, fw string) ([]proxmox.FirewallRule, error) {
	return f.fwRules[fw], f.fwErr[fw+" rules"]
}

func (f *fakePVE) SecurityGroups(context.Context) ([]proxmox.FirewallName, error) {
	return f.fwGroups, nil
}

func (f *fakePVE) SecurityGroupRules(_ context.Context, group string) ([]proxmox.FirewallRule, error) {
	return f.fwRules[group], nil
}

func (f *fakePVE) IPSets(context.Context, string) ([]proxmox.FirewallName, error) {
	return f.fwSets, nil
}

func (f *fakePVE) IPSet(context.Context, string, string) ([]proxmox.IPSetEntry, error) {
	return f.fwEntries, nil
}

func (f *fakePVE) FirewallAliases(context.Context, string) ([]proxmox.FirewallName, error) {
	return f.fwAliases, nil
}

func (f *fakePVE) GuestConfig(_ context.Context, node, typ string, id int64) (proxmox.VMConfig, error) {
	f.fwAsked = append(f.fwAsked, proxmox.GuestFirewall(node, typ, id)+" config")
	return f.fwConfig, nil
}

func sdnAnswer[T any](answer string, err error) (l []T, _ error) {
	if answer != "" && err == nil {
		err = json.Unmarshal([]byte(answer), &l)
	}
	return l, err
}

func (f *fakePVE) SDNZones(context.Context) ([]proxmox.SDNObject, error) {
	return sdnAnswer[proxmox.SDNObject](f.sdnZones, f.sdnErr["zones"])
}

func (f *fakePVE) SDNVnets(context.Context) ([]proxmox.SDNObject, error) {
	return sdnAnswer[proxmox.SDNObject](f.sdnVnets, f.sdnErr["vnets"])
}

func (f *fakePVE) SDNSubnets(_ context.Context, vnet string) ([]proxmox.SDNObject, error) {
	f.sdnAsked = append(f.sdnAsked, vnet)
	return sdnAnswer[proxmox.SDNObject](f.sdnSubnets[vnet], f.sdnErr[vnet])
}

func (f *fakePVE) SDNZoneStatus(_ context.Context, node string) ([]proxmox.SDNStatus, error) {
	f.sdnAsked = append(f.sdnAsked, node)
	return sdnAnswer[proxmox.SDNStatus](f.sdnStatus[node], f.sdnErr[node])
}

func (f *fakePVE) SDNVnetStatus(_ context.Context, node, zone string) ([]proxmox.SDNStatus, error) {
	return sdnAnswer[proxmox.SDNStatus](f.sdnStatus[node+" "+zone], f.sdnErr[node+" "+zone])
}

func (f *fakePVE) HAStatus(context.Context) ([]proxmox.HAEntry, error) { return f.ha, f.haErr }

func (f *fakePVE) ReplicationJobs(_ context.Context, node string) ([]proxmox.ReplicationJob, error) {
	return f.replications[node], f.replicationsErr
}

func (f *fakePVE) BackupJobs(context.Context) ([]proxmox.BackupJob, error) { return f.jobs, f.jobsErr }

func (f *fakePVE) NotBackedUp(context.Context) ([]proxmox.GuestRef, error) { return f.notBackedUp, nil }

func (f *fakePVE) BackupTasks(_ context.Context, node string, _ int) ([]proxmox.Task, error) {
	return f.backupTasks[node], nil
}

func (f *fakePVE) TaskLog(_ context.Context, node, upid string, limit int) ([]string, error) {
	f.logMu.Lock()
	defer f.logMu.Unlock()
	if l, ok := f.logs[upid]; ok {
		f.logAsked = append(f.logAsked, node+" "+upid)
		return l[:min(len(l), limit)], f.logErr
	}
	f.logAsked = append(f.logAsked, node+" "+upid)
	return f.taskLog, f.logErr
}

func (f *fakePVE) NodeUsage(_ context.Context, node, timeframe string) ([]proxmox.Sample, error) {
	f.asked = append(f.asked, node+" "+timeframe)
	return f.samples, f.usageErr
}

func (f *fakePVE) GuestUsage(_ context.Context, node, typ string, vmid int64, timeframe string) ([]proxmox.Sample, error) {
	f.asked = append(f.asked, fmt.Sprintf("%s/%s/%d %s", node, typ, vmid, timeframe))
	return f.samples, f.usageErr
}

func (f *fakePVE) AllResources(context.Context) ([]proxmox.Resource, error) {
	f.calls++
	return f.resources, f.err
}

func (f *fakePVE) ClusterStatus(context.Context) ([]proxmox.ClusterStatus, error) {
	return f.status, f.statusErr
}

func example() *fakePVE {
	disk := func(node, name string, shared, used proxmox.Int, status string) proxmox.Resource {
		return proxmox.Resource{Type: "storage", Node: node, Storage: name, Shared: shared, Disk: used, MaxDisk: 100, Status: status}
	}
	vm := func(id proxmox.Int, node, status string) proxmox.Resource {
		return proxmox.Resource{Type: "qemu", VMID: id, Node: node, Status: status, CPU: 0.5, MaxCPU: 4}
	}
	template, busy, container, ha := vm(90, "pve1", "stopped"), vm(12, "pve1", "stopped"), vm(13, "pve1", "running"), vm(14, "pve1", "stopped")
	template.Template, busy.Lock, busy.Pool, container.Type, ha.HAState = 1, "clone", "mine", "lxc", "error"
	return &fakePVE{
		resources: []proxmox.Resource{
			vm(20, "pve2", "running"), template, busy, container, ha, vm(11, "pve1", "running"), vm(15, "pve1", "unknown"),
			{Type: "node", Node: "pve2", Status: "offline"}, {Type: "node", Node: "pve1", Status: "online"},
			disk("pve1", "local", 0, 50, "available"), disk("pve1", "filling", 0, 85, "available"), disk("pve1", "full", 0, 95, "available"),
			disk("pve1", "nfs", 1, 50, "available"), disk("pve2", "nfs", 1, 0, "unknown"), {Type: "sdn"}, {Type: "pool"},
		},
		status: []proxmox.ClusterStatus{{Type: "cluster", Name: "example", Quorate: 1}, {Type: "node", Name: "pve1", Online: 1}, {Type: "node", Name: "pve2"}},
	}
}

func TestMap(t *testing.T) {
	m, err := readMap(context.Background(), example(), "mine")
	if err != nil {
		t.Fatal(err)
	}
	if m.Cluster != (Cluster{Name: "example", State: Healthy}) {
		t.Errorf("cluster = %+v", m.Cluster)
	}
	if len(m.Nodes) != 2 || m.Nodes[0].Name != "pve1" || m.Nodes[0].State != Healthy || m.Nodes[1].State != Failed || m.Nodes[1].Reason == "" {
		t.Fatalf("nodes = %+v", m.Nodes)
	}
	wantGuests := []struct {
		id    int64
		kind  string
		state State
	}{{11, "vm", Healthy}, {12, "vm", Busy}, {13, "container", Healthy}, {14, "vm", Failed}, {15, "vm", Unknown}, {90, "template", Stopped}}
	if len(m.Nodes[0].Guests) != len(wantGuests) {
		t.Fatalf("guests = %+v", m.Nodes[0].Guests)
	}
	for i, want := range wantGuests {
		if g := m.Nodes[0].Guests[i]; g.ID != want.id || g.Kind != want.kind || g.State != want.state || g.Operator != (g.ID == 12) {
			t.Errorf("guest %d = %+v, want %+v", i, g, want)
		}
	}
	if g := m.Nodes[1].Guests[0]; g.State != Unknown || g.Reason == "" {
		t.Errorf("a running VM on a node that is gone = %+v, want it unknown with the reason", g)
	}
	if got := m.Nodes[0].Guests[0].CPU; got != (Usage{2, 4}) {
		t.Errorf("CPU = %+v, want 2 of 4 cores", got)
	}
	states := map[string]State{}
	for _, s := range append(m.Nodes[0].Storages, m.Shared...) {
		states[s.Name] = s.State
	}
	for name, want := range map[string]State{"local": Healthy, "filling": Warning, "full": Failed, "nfs": Unknown} {
		if states[name] != want {
			t.Errorf("storage %s is %s, want %s", name, states[name], want)
		}
	}
	if len(m.Shared) != 1 || !strings.Contains(m.Shared[0].Reason, "pve2") {
		t.Errorf("shared storages = %+v, want nfs once, with the node that misses it", m.Shared)
	}
}

func TestMapOfALimitedToken(t *testing.T) {
	pve := &fakePVE{resources: []proxmox.Resource{{Type: "qemu", VMID: 1, Node: "pve1", Status: "running"}},
		statusErr: &proxmox.APIError{StatusCode: http.StatusForbidden}}
	m, err := readMap(context.Background(), pve, "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Cluster.State != Unknown || !strings.Contains(m.Cluster.Reason, "Sys.Audit") {
		t.Errorf("cluster = %+v, want it to say what the token lacks", m.Cluster)
	}
	if n := m.Nodes[0]; n.State != Unknown || !strings.Contains(n.Reason, "/nodes/pve1") || n.Guests[0].State != Healthy || n.Guests[0].Operator {
		t.Errorf("node = %+v", n)
	}
}

func TestClusterStates(t *testing.T) {
	node := proxmox.ClusterStatus{Type: "node", Name: "pve1", Online: 1}
	if m := buildMap(nil, []proxmox.ClusterStatus{{Type: "cluster", Name: "c"}, node}, ""); m.Cluster.State != Failed || !strings.Contains(m.Cluster.Reason, "quorum") {
		t.Errorf("without quorum: %+v", m.Cluster)
	}
	if m := buildMap(nil, []proxmox.ClusterStatus{node}, ""); m.Cluster != (Cluster{Name: "pve1", State: Healthy}) {
		t.Errorf("a single server: %+v", m.Cluster)
	}
}

func get(h http.Handler, host, path string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestServer(t *testing.T) {
	pve := example()
	s := NewServer(pve, "mine", nil, nil, logr.Discard())
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	h := s.Handler()
	read := func() (a answer) {
		t.Helper()
		if err := json.Unmarshal(get(h, "localhost:8082", "/api/map").Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}

	read()
	if a := read(); pve.calls != 1 || a.Map == nil || a.Error != "" {
		t.Errorf("two visitors at once: %d calls of Proxmox, want 1; %+v", pve.calls, a)
	}
	first := now
	now = now.Add(Refresh)
	pve.err = errors.New("dial 192.0.2.10: refused")
	if a := read(); a.Map == nil || a.Error == "" || strings.Contains(a.Error, "192.0.2.10") || !a.Updated.Equal(first) {
		t.Errorf("while Proxmox is away: %+v, want the old map, its time, and an error without details", a)
	}
	now = now.Add(Refresh)
	pve.err = nil
	if a := read(); a.Error != "" || !a.Updated.Equal(now) {
		t.Errorf("when Proxmox is back: %+v", a)
	}
	pve.statusErr = errors.New("timeout")
	now = now.Add(Refresh)
	if a := read(); a.Error == "" {
		t.Error("an error of the cluster's state that isn't about permissions is hidden")
	}
}

func TestServerProtection(t *testing.T) {
	h := NewServer(example(), "", nil, nil, logr.Discard()).Handler()
	for host, want := range map[string]int{"localhost:8082": 200, "127.0.0.1:8082": 200, "[::1]:8082": 200, "localhost": 200,
		"evil.example.com": 421, "localhost.example.com:8082": 421, "192.0.2.1:8082": 421} {
		for _, path := range []string{"/", "/api/map"} {
			if got := get(h, host, path).Code; got != want {
				t.Errorf("%s as %s = %d, want %d", path, host, got, want)
			}
		}
	}
	page := get(h, "localhost", "/")
	if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "unsafe") {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
	for _, bad := range []string{"<style", "style=", "onclick=", "https://"} {
		if strings.Contains(page.Body.String(), bad) {
			t.Errorf("the page has %q, which its Content-Security-Policy blocks", bad)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "http://localhost/api/map", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want it refused", w.Code)
	}
}
