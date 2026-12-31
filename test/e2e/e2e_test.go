//go:build e2e

// Package e2e runs the operator against a real Proxmox VE cluster and a local API
// server (envtest). It creates, scales and deletes real VMs; see
// docs/development.md#end-to-end-tests for its settings.
package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/controller"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// settings come from the environment.
type settings struct {
	template, storage, isoStorage, bridge, pool string
	vlan                                        *int32
	nodes                                       []string
	vmids                                       *controller.VMIDRange
	userData                                    string
	sweep                                       bool
	timeout                                     time.Duration
}

func load(t *testing.T) (settings, proxmox.Config) {
	t.Helper()
	need := func(k string) string {
		v := os.Getenv(k)
		if v == "" {
			t.Skipf("%s is not set; see docs/development.md#end-to-end-tests", k)
		}
		return v
	}
	cfg := proxmox.Config{
		URL:         need("PROXMOX_URL"),
		TokenID:     need("PROXMOX_TOKEN_ID"),
		TokenSecret: need("PROXMOX_TOKEN_SECRET"),
		CAFile:      os.Getenv("PROXMOX_CA_FILE"),
	}
	cfg.InsecureSkipVerify, _ = strconv.ParseBool(os.Getenv("PROXMOX_INSECURE_SKIP_VERIFY"))
	s := settings{
		template:   need("E2E_TEMPLATE"),
		storage:    need("E2E_STORAGE"),
		isoStorage: need("E2E_ISO_STORAGE"),
		bridge:     envOr("E2E_BRIDGE", "vmbr0"),
		pool:       envOr("E2E_POOL", "proxmox-operator"),
		// Cloning, booting and installing the guest agent.
		timeout: 40 * time.Minute,
	}
	if v := os.Getenv("E2E_VLAN"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			t.Fatalf("E2E_VLAN: %v", err)
		}
		s.vlan = ptr(int32(n))
	}
	if v := os.Getenv("E2E_NODES"); v != "" {
		s.nodes = strings.Split(v, ",")
	}
	s.sweep, _ = strconv.ParseBool(os.Getenv("E2E_SWEEP"))
	var err error
	if s.vmids, err = controller.ParseVMIDRange(os.Getenv("E2E_VMID_RANGE")); err != nil {
		t.Fatal(err)
	}
	if f := os.Getenv("E2E_USERDATA_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s.userData = string(b)
	}
	return s, cfg
}

func TestVMNodePoolAgainstProxmox(t *testing.T) {
	s, pveCfg := load(t)
	ctrl.SetLogger(zap.New(zap.UseDevMode(true)))
	ctx, cancel := context.WithCancel(context.Background())
	pve, err := proxmox.NewClient(pveCfg)
	if err != nil {
		t.Fatal(err)
	}
	if s.sweep {
		sweep(t, ctx, pve, s)
	}

	// A local API server with the CRDs, and the operator in-process.
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "charts", "proxmox-operator", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	env.ControlPlane.GetAPIServer().Configure().Set("advertise-address", "127.0.0.1")
	restCfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-in first-out and after every defer, so the operator and the API
	// server stop here rather than in a defer: deleting the node pool needs both.
	t.Cleanup(func() {
		cancel()
		_ = env.Stop()
	})

	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)
	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
	if err != nil {
		t.Fatal(err)
	}
	clusterID := clusterPrefix + strconv.FormatInt(time.Now().Unix(), 36)
	if err := (&controller.CloudInitConfigReconciler{Client: mgr.GetClient(), Proxmox: pve, ResyncPeriod: time.Minute}).SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	if err := (&controller.VMNodePoolReconciler{
		Client: mgr.GetClient(), Proxmox: pve, Recorder: mgr.GetEventRecorder("e2e"),
		ResyncPeriod: time.Minute, Pool: s.pool, VMIDs: s.vmids, ClusterID: clusterID,
	}).SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	go func() {
		if err := mgr.Start(ctx); err != nil {
			t.Errorf("manager: %v", err)
		}
	}()
	c, err := client.New(restCfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	cic := &v1alpha1.CloudInitConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e"},
		Spec: v1alpha1.CloudInitConfigSpec{
			Template:   v1alpha1.TemplateSelector{Name: s.template},
			Storage:    s.storage,
			ISOStorage: s.isoStorage,
			Network:    v1alpha1.VMNetworkSpec{NetworkSpec: v1alpha1.NetworkSpec{Bridge: s.bridge, VLAN: s.vlan}},
			UserData:   s.userData,
			Tags:       []string{"e2e"},
		},
	}
	if err := c.Create(ctx, cic); err != nil {
		t.Fatal(err)
	}
	waitFor(t, s.timeout, "the CloudInitConfig to be Ready", func() (bool, string) {
		var got v1alpha1.CloudInitConfig
		if err := c.Get(ctx, types.NamespacedName{Name: cic.Name}, &got); err != nil {
			return false, err.Error()
		}
		cond := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady)
		return cond != nil && cond.Status == metav1.ConditionTrue, fmt.Sprintf("%+v", cond)
	})

	nodePool := &v1alpha1.VMNodePool{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e"},
		Spec: v1alpha1.VMNodePoolSpec{
			CloudInitConfigRef: v1alpha1.CloudInitConfigReference{Name: cic.Name},
			Replicas:           ptr(int32(2)),
			VM:                 v1alpha1.VMSpec{Cores: 1, Memory: resource.MustParse("1Gi"), DiskSize: ptr(resource.MustParse("8Gi"))},
			Placement:          v1alpha1.Placement{Nodes: s.nodes},
		},
	}
	if err := c.Create(ctx, nodePool); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup(t, c, nodePool, s.timeout)
		if left := leftovers(t, context.Background(), pve, s, clusterID); len(left) > 0 {
			t.Errorf("left on Proxmox after deleting the node pool: %v", left)
		}
	})

	waitNodePool(t, ctx, c, nodePool.Name, s.timeout, "2 VMs Ready", func(cl v1alpha1.VMNodePool) bool {
		return cl.Status.ReadyReplicas == 2 && readyCond(cl) == metav1.ConditionTrue
	})

	// Ready means the guest agent reported an address. Its host name proves that
	// cloud-init read the operator's ISO.
	var ready v1alpha1.VMNodePool
	if err := c.Get(ctx, types.NamespacedName{Name: nodePool.Name}, &ready); err != nil {
		t.Fatal(err)
	}
	for _, vm := range ready.Status.VMs {
		if len(vm.Addresses) == 0 {
			t.Errorf("VM %s is Ready without addresses", vm.Name)
		}
		host, err := pve.GuestHostName(ctx, vm.Node, int(vm.VMID))
		if err != nil || host != vm.Name {
			t.Errorf("VM %s: guest host name = %q, %v; want %q", vm.Name, host, err, vm.Name)
		}
		t.Logf("VM %s (VMID %d) on %s: host name %q, addresses %v", vm.Name, vm.VMID, vm.Node, host, vm.Addresses)
	}

	// A VM deleted behind the operator's back is replaced.
	gone := ready.Status.VMs[0]
	destroy(t, ctx, pve, gone.Node, int(gone.VMID))
	waitNodePool(t, ctx, c, nodePool.Name, s.timeout, gone.Name+" to be replaced", func(cl v1alpha1.VMNodePool) bool {
		for _, vm := range cl.Status.VMs {
			if vm.Name == gone.Name {
				return false
			}
		}
		return cl.Status.ReadyReplicas == 2 && readyCond(cl) == metav1.ConditionTrue
	})

	// Scale down to one.
	scale(t, ctx, c, nodePool.Name, 1)
	waitNodePool(t, ctx, c, nodePool.Name, s.timeout, "1 VM", func(cl v1alpha1.VMNodePool) bool {
		return len(cl.Status.VMs) == 1 && readyCond(cl) == metav1.ConditionTrue
	})

	// Hold the VMs for inspection when E2E_HOLD is set, for example 5m.
	if d, err := time.ParseDuration(os.Getenv("E2E_HOLD")); err == nil {
		t.Logf("holding for %s", d)
		time.Sleep(d)
	}
}

// clusterPrefix starts the cluster ID of every e2e run, which the operator writes into
// its VMs' descriptions.
const clusterPrefix = "e2e-"

// ownedVMs returns the VMs in the operator's pool that belong to a cluster whose ID
// starts with clusterID.
func ownedVMs(t *testing.T, ctx context.Context, pve *proxmox.Client, s settings, clusterID string) []proxmox.Resource {
	t.Helper()
	all, err := pve.Resources(ctx, proxmox.ResourceVM)
	if err != nil {
		t.Fatalf("listing VMs: %v", err)
	}
	var owned []proxmox.Resource
	for _, r := range all {
		if r.Type != "qemu" || r.IsTemplate() || r.Pool != s.pool || !strings.HasPrefix(r.Name, "e2e-") {
			continue
		}
		cfg, err := pve.VMConfig(ctx, r.Node, int(r.VMID))
		if proxmox.IsNotFound(err) {
			continue
		}
		if err != nil {
			t.Fatalf("reading VM %d: %v", r.VMID, err)
		}
		if strings.Contains(cfg["description"], "pvekit.dev/cluster: "+clusterID) {
			owned = append(owned, r)
		}
	}
	return owned
}

// isos returns the cloud-init ISOs of e2e VMs, by volume ID, with a node to reach each.
func isos(t *testing.T, ctx context.Context, pve *proxmox.Client, s settings) map[string][]string {
	t.Helper()
	nodes, err := pve.Resources(ctx, proxmox.ResourceNode)
	if err != nil {
		t.Fatalf("listing nodes: %v", err)
	}
	found := map[string][]string{}
	for _, n := range nodes {
		if n.Status != "online" {
			continue
		}
		vols, err := pve.StorageContent(ctx, n.Node, s.isoStorage, "iso")
		if err != nil {
			t.Logf("listing %s on %s: %v", s.isoStorage, n.Node, err)
			continue
		}
		for _, v := range vols {
			if strings.HasPrefix(v.VolID, s.isoStorage+":iso/pvekit-e2e-") {
				found[v.VolID] = append(found[v.VolID], n.Node)
			}
		}
	}
	return found
}

// leftovers lists what a finished run should have deleted: its VMs, and e2e ISOs.
func leftovers(t *testing.T, ctx context.Context, pve *proxmox.Client, s settings, clusterID string) []string {
	t.Helper()
	var left []string
	for _, r := range ownedVMs(t, ctx, pve, s, clusterID) {
		left = append(left, fmt.Sprintf("VM %s (%d on %s)", r.Name, r.VMID, r.Node))
	}
	for vol, nodes := range isos(t, ctx, pve, s) {
		left = append(left, fmt.Sprintf("ISO %s on %v", vol, nodes))
	}
	return left
}

// sweep deletes the VMs and ISOs an earlier, killed run left behind. It would also
// delete those of a run in progress, so it's opt-in (E2E_SWEEP).
func sweep(t *testing.T, ctx context.Context, pve *proxmox.Client, s settings) {
	t.Helper()
	for _, r := range ownedVMs(t, ctx, pve, s, clusterPrefix) {
		t.Logf("sweeping VM %s (%d on %s)", r.Name, r.VMID, r.Node)
		destroy(t, ctx, pve, r.Node, int(r.VMID))
	}
	for vol, nodes := range isos(t, ctx, pve, s) {
		for _, node := range nodes {
			t.Logf("sweeping ISO %s on %s", vol, node)
			upid, err := pve.DeleteVolume(ctx, node, s.isoStorage, vol)
			if err == nil {
				err = pve.WaitTask(ctx, upid, 5*time.Minute)
			}
			// On shared storage the first node's delete removes it for all of them.
			if err != nil {
				t.Logf("deleting %s on %s: %v", vol, node, err)
			}
		}
	}
}

// destroy powers a VM off and deletes it with its disks.
func destroy(t *testing.T, ctx context.Context, pve *proxmox.Client, node string, vmid int) {
	t.Helper()
	status, err := pve.VMStatus(ctx, node, vmid)
	if err != nil {
		t.Fatalf("reading VM %d: %v", vmid, err)
	}
	if status.Status == "running" {
		upid, err := pve.StopVM(ctx, node, vmid)
		if err == nil {
			err = pve.WaitTask(ctx, upid, 5*time.Minute)
		}
		if err != nil {
			t.Fatalf("stopping VM %d: %v", vmid, err)
		}
	}
	upid, err := pve.DeleteVM(ctx, node, vmid)
	if err == nil {
		err = pve.WaitTask(ctx, upid, 5*time.Minute)
	}
	if err != nil {
		t.Fatalf("deleting VM %d: %v", vmid, err)
	}
}

// cleanup deletes the node pool and waits until its VMs are gone.
func cleanup(t *testing.T, c client.Client, nodePool *v1alpha1.VMNodePool, timeout time.Duration) {
	ctx := context.Background()
	if err := c.Delete(ctx, nodePool); err != nil {
		t.Errorf("deleting the node pool: %v", err)
		return
	}
	waitFor(t, timeout, "the node pool and its VMs to be deleted", func() (bool, string) {
		var got v1alpha1.VMNodePool
		err := c.Get(ctx, types.NamespacedName{Name: nodePool.Name}, &got)
		if err != nil {
			return client.IgnoreNotFound(err) == nil, err.Error()
		}
		return false, fmt.Sprintf("%d VMs left: %s", len(got.Status.VMs), describe(got))
	})
}

func scale(t *testing.T, ctx context.Context, c client.Client, name string, n int32) {
	t.Helper()
	var cl v1alpha1.VMNodePool
	if err := c.Get(ctx, types.NamespacedName{Name: name}, &cl); err != nil {
		t.Fatal(err)
	}
	cl.Spec.Replicas = &n
	if err := c.Update(ctx, &cl); err != nil {
		t.Fatal(err)
	}
}

func waitNodePool(t *testing.T, ctx context.Context, c client.Client, name string, timeout time.Duration, what string, ok func(v1alpha1.VMNodePool) bool) {
	t.Helper()
	waitFor(t, timeout, what, func() (bool, string) {
		var cl v1alpha1.VMNodePool
		if err := c.Get(ctx, types.NamespacedName{Name: name}, &cl); err != nil {
			return false, err.Error()
		}
		return ok(cl), describe(cl)
	})
}

func waitFor(t *testing.T, timeout time.Duration, what string, check func() (bool, string)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		ok, state := check()
		if state != last {
			t.Logf("waiting for %s: %s", what, state)
			last = state
		}
		if ok {
			return
		}
		time.Sleep(3 * time.Second)
	}
	t.Fatalf("timed out waiting for %s; last state: %s", what, last)
}

func describe(cl v1alpha1.VMNodePool) string {
	var vms []string
	for _, v := range cl.Status.VMs {
		vms = append(vms, fmt.Sprintf("%s(%d@%s %s %v %s)", v.Name, v.VMID, v.Node, v.Phase, v.Addresses, v.Message))
	}
	cond := meta.FindStatusCondition(cl.Status.Conditions, v1alpha1.ConditionReady)
	msg := ""
	if cond != nil {
		msg = fmt.Sprintf("%s/%s %s", cond.Status, cond.Reason, cond.Message)
	}
	return fmt.Sprintf("Ready=%s vms=[%s]", msg, strings.Join(vms, " "))
}

func readyCond(cl v1alpha1.VMNodePool) metav1.ConditionStatus {
	if c := meta.FindStatusCondition(cl.Status.Conditions, v1alpha1.ConditionReady); c != nil {
		return c.Status
	}
	return metav1.ConditionUnknown
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func ptr[T any](v T) *T { return &v }
