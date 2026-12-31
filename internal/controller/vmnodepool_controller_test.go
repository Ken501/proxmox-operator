package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

const (
	testPool    = "proxmox-operator"
	testCluster = "test-cluster"
)

func TestVMNodePoolChecks(t *testing.T) {
	tests := []struct {
		name        string
		configReady *bool // nil: no config
		mutate      func(*v1alpha1.VMNodePoolSpec)
		wantConfig  metav1.ConditionStatus
		wantStatus  metav1.ConditionStatus
		wantReason  string
		wantMessage string
	}{
		{
			name:        "config missing",
			mutate:      func(*v1alpha1.VMNodePoolSpec) {},
			wantConfig:  metav1.ConditionFalse,
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonCloudInitConfigNotFound,
			wantMessage: "doesn't exist",
		},
		{
			name:        "config not ready",
			configReady: ptr(false),
			mutate:      func(*v1alpha1.VMNodePoolSpec) {},
			wantConfig:  metav1.ConditionFalse,
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonCloudInitConfigNotReady,
			wantMessage: "template missing",
		},
		{
			name:        "valid, no replicas",
			configReady: ptr(true),
			mutate:      func(s *v1alpha1.VMNodePoolSpec) { s.Placement.Nodes = []string{"pve1", "pve3"} },
			wantConfig:  metav1.ConditionTrue,
			wantStatus:  metav1.ConditionTrue,
			wantReason:  v1alpha1.ReasonReady,
			wantMessage: "0/0 VMs ready",
		},
		{
			name:        "unknown placement node",
			configReady: ptr(true),
			mutate:      func(s *v1alpha1.VMNodePoolSpec) { s.Placement.Nodes = []string{"pve1", "pve9"} },
			wantConfig:  metav1.ConditionTrue,
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonNodeNotFound,
			wantMessage: "pve9",
		},
		{
			name:        "weight for an unknown node",
			configReady: ptr(true),
			mutate: func(s *v1alpha1.VMNodePoolSpec) {
				s.Placement.Weights = map[string]v1alpha1.NodeWeight{"pve1": 2, "pve8": 1}
			},
			wantConfig:  metav1.ConditionTrue,
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonNodeNotFound,
			wantMessage: "pve8",
		},
		{
			name:        "memory not in whole MiB",
			configReady: ptr(true),
			mutate:      func(s *v1alpha1.VMNodePoolSpec) { s.VM.Memory = resource.MustParse("1000M") },
			wantConfig:  metav1.ConditionTrue,
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonInvalidSpec,
			wantMessage: "whole number of MiB",
		},
		{
			name:        "memory too small",
			configReady: ptr(true),
			mutate:      func(s *v1alpha1.VMNodePoolSpec) { s.VM.Memory = resource.MustParse("8Mi") },
			wantConfig:  metav1.ConditionTrue,
			wantStatus:  metav1.ConditionFalse,
			wantReason:  v1alpha1.ReasonInvalidSpec,
			wantMessage: "less than the 16Mi",
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			suffix := fmt.Sprint(i)
			configName := "check-config-" + suffix
			if tt.configReady != nil {
				cic := validCloudInitConfig(configName)
				create(t, cic)
				setReady(t, cic, *tt.configReady)
			}
			nodePool := validVMNodePool("check-vmnp-"+suffix, configName)
			tt.mutate(&nodePool.Spec)
			create(t, nodePool)

			r := newNodePoolReconciler(newFakeProxmox())
			if err := reconcileOnce(t, r, nodePool.Name); err != nil {
				t.Fatalf("Reconcile: %v", err)
			}

			got := getNodePool(t, nodePool.Name)
			if c := condition(t, got.Status.Conditions, v1alpha1.ConditionCloudInitConfigReady); c.Status != tt.wantConfig {
				t.Errorf("CloudInitConfigReady = %s (%s), want %s", c.Status, c.Message, tt.wantConfig)
			}
			c := condition(t, got.Status.Conditions, v1alpha1.ConditionReady)
			if c.Status != tt.wantStatus || c.Reason != tt.wantReason {
				t.Errorf("Ready = %s/%s (%s), want %s/%s", c.Status, c.Reason, c.Message, tt.wantStatus, tt.wantReason)
			}
			if !strings.Contains(c.Message, tt.wantMessage) {
				t.Errorf("Ready message = %q, want it to contain %q", c.Message, tt.wantMessage)
			}
			if len(got.Status.VMs) != 0 {
				t.Errorf("status.vms = %+v, want none", got.Status.VMs)
			}
		})
	}
}

func TestVMNodePoolLifecycle(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "lifecycle-config", func(s *v1alpha1.CloudInitConfigSpec) {
		s.Network.VLAN = ptr(int32(20))
		s.Tags = []string{"web"}
		s.User = "ops"
		s.UserData = "#cloud-config\npackages: [nginx]\n"
	})
	nodePool := validVMNodePool("lifecycle", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(2))
	nodePool.Spec.VM.DiskSize = ptr(resource.MustParse("10Gi"))
	create(t, nodePool)

	// Pass 1 records two VMs and starts their clones.
	mustReconcile(t, r, nodePool.Name)
	got := getNodePool(t, nodePool.Name)
	if len(got.Finalizers) != 1 || got.Finalizers[0] != v1alpha1.Finalizer {
		t.Errorf("finalizers = %v, want [%s]", got.Finalizers, v1alpha1.Finalizer)
	}
	if len(got.Status.VMs) != 2 || pve.clones() != 2 {
		t.Fatalf("after pass 1: status.vms = %+v, clones = %d; want 2 and 2", got.Status.VMs, pve.clones())
	}
	nodes := map[string]bool{}
	for _, e := range got.Status.VMs {
		if e.Phase != v1alpha1.VMPhaseCreating || !strings.HasPrefix(e.Name, "lifecycle-") || len(e.Name) != len("lifecycle-")+5 {
			t.Errorf("new VM = %+v, want phase Creating and a name like lifecycle-xxxxx", e)
		}
		nodes[e.Node] = true
	}
	// pve2 (28Gi free) and pve1 (24Gi free) have the most free memory, and the two
	// VMs go to different nodes.
	if !nodes["pve2"] || !nodes["pve1"] {
		t.Errorf("VMs placed on %v, want pve2 and pve1", nodes)
	}
	expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonProvisioning)

	// Pass 2: the clones are still running (and invisible), nothing else happens.
	mustReconcile(t, r, nodePool.Name)
	if n := pve.clones(); n != 2 {
		t.Fatalf("clones = %d after pass 2, want still 2", n)
	}

	// Pass 3 configures, attaches the ISO and starts. Until the guest agents answer
	// the VMs are Starting.
	pve.completeClones()
	pve.agentDown = true
	mustReconcile(t, r, nodePool.Name)
	mustReconcile(t, r, nodePool.Name)
	got = getNodePool(t, nodePool.Name)
	for _, e := range got.Status.VMs {
		if e.Phase != v1alpha1.VMPhaseStarting || !strings.Contains(e.Message, "waiting for the QEMU guest agent") {
			t.Errorf("VM %s = %s (%s), want Starting, waiting for the agent", e.Name, e.Phase, e.Message)
		}
	}
	expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonProvisioning)

	// The agents answer: the VMs are Ready with their addresses.
	pve.agentDown = false
	mustReconcile(t, r, nodePool.Name)
	got = getNodePool(t, nodePool.Name)
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
	if got.Status.Replicas != 2 || got.Status.ReadyReplicas != 2 {
		t.Errorf("replicas/readyReplicas = %d/%d, want 2/2", got.Status.Replicas, got.Status.ReadyReplicas)
	}
	if res := got.Status.Resources; res == nil || res.Cores != 4 || res.Memory.String() != "4Gi" {
		t.Errorf("resources = %+v, want 4 cores and 4Gi", res)
	}

	for _, e := range got.Status.VMs {
		if e.Phase != v1alpha1.VMPhaseReady {
			t.Errorf("VM %s phase = %s (%s), want Ready", e.Name, e.Phase, e.Message)
		}
		v := pve.vms[int(e.VMID)]
		want := map[string]string{
			"cores":  "2",
			"memory": "2048",
			"onboot": "1",
			"agent":  "enabled=1",
			"tags":   "pvekit;lifecycle;web",
			"ide2":   "local:iso/pvekit-" + e.Name + ".iso,media=cdrom",
		}
		if !strings.HasPrefix(v.cfg["net0"], "virtio=BC:24:11:") || !strings.HasSuffix(v.cfg["net0"], ",bridge=vmbr0,tag=20") {
			t.Errorf("VM %s net0 = %q, want virtio with a new MAC on vmbr0 tag 20", e.Name, v.cfg["net0"])
		}
		// Only net0's addresses, IPv4 first, without loopback and link-local ones.
		wantAddrs := fmt.Sprintf("10.0.%d.%d,2001:db8::%x", e.VMID/256%256, e.VMID%256, e.VMID)
		if got := strings.Join(e.Addresses, ","); got != wantAddrs {
			t.Errorf("VM %s addresses = %s, want %s", e.Name, got, wantAddrs)
		}
		for k, w := range want {
			if v.cfg[k] != w {
				t.Errorf("VM %s %s = %q, want %q", e.Name, k, v.cfg[k], w)
			}
		}
		if !strings.Contains(v.cfg["scsi0"], "size=10240M") {
			t.Errorf("VM %s scsi0 = %q, want size=10240M", e.Name, v.cfg["scsi0"])
		}
		if v.pool != testPool || !v.running || !ownedBy(v.cfg["description"], testCluster, "lifecycle") {
			t.Errorf("VM %s pool=%q running=%v description=%q", e.Name, v.pool, v.running, v.cfg["description"])
		}
		iso := string(pve.isos[e.Node+"/local:iso/pvekit-"+e.Name+".iso"])
		for _, want := range []string{"cidata", "hostname: " + e.Name, "name: ops", "nginx", "qemu-guest-agent", "systemctl start qemu-guest-agent", "instance-id: " + e.Name} {
			if !strings.Contains(iso, want) {
				t.Errorf("VM %s ISO lacks %q", e.Name, want)
			}
		}
	}

	// Scaling down deletes one VM and its ISO.
	got.Spec.Replicas = ptr(int32(1))
	if err := k8sClient.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	got = getNodePool(t, nodePool.Name)
	if len(got.Status.VMs) != 1 || got.Status.Replicas != 1 || len(pve.isos) != 1 || len(ownedVMs(pve)) != 1 {
		t.Fatalf("after scaling down: status.vms = %+v, ISOs = %d, VMs = %v", got.Status.VMs, len(pve.isos), ownedVMs(pve))
	}
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)

	// Deleting the node pool deletes the last VM, then releases the node pool.
	if err := k8sClient.Delete(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	stale := getNodePool(t, nodePool.Name)
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: nodePool.Name}, &got); err == nil {
		t.Fatalf("node pool still exists: finalizers %v, status %+v", got.Finalizers, got.Status.VMs)
	}
	if len(ownedVMs(pve)) != 0 || len(pve.isos) != 0 {
		t.Errorf("left behind: VMs %v, ISOs %d", ownedVMs(pve), len(pve.isos))
	}

	// A cache that still has the node pool isn't an error.
	r.Client = staleClient{r.Client, &stale}
	mustReconcile(t, r, nodePool.Name)
}

// staleClient answers with an old copy of a node pool, as a cache that is behind does.
type staleClient struct {
	client.Client
	nodePool *v1alpha1.VMNodePool
}

func (c staleClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if np, ok := obj.(*v1alpha1.VMNodePool); ok && key.Name == c.nodePool.Name {
		c.nodePool.DeepCopyInto(np)
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func TestVMNodePoolCloneFailureBacksOff(t *testing.T) {
	pve := newFakeProxmox()
	pve.cloneErr = errors.New("403 Permission check failed (/storage/local-lvm, Datastore.AllocateSpace)")
	r := newNodePoolReconciler(pve)
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	cic := readyConfig(t, pve, "failure-config", nil)
	nodePool := validVMNodePool("failure", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)

	mustReconcile(t, r, nodePool.Name)
	got := getNodePool(t, nodePool.Name)
	if len(got.Status.VMs) != 0 {
		t.Errorf("status.vms = %+v, want the failed VM dropped", got.Status.VMs)
	}
	c := expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonVMFailed)
	if !strings.Contains(c.Message, "Datastore.AllocateSpace") {
		t.Errorf("Ready message = %q, want Proxmox's error", c.Message)
	}
	if !strings.Contains(drainEvents(r), "CreateFailed") {
		t.Error("no CreateFailed event")
	}

	// Within the backoff nothing is cloned.
	mustReconcile(t, r, nodePool.Name)
	if n := pve.clones(); n != 1 {
		t.Errorf("clones during backoff = %d, want 1", n)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionFalse, v1alpha1.ReasonLimitReached)

	// After it, cloning is retried and works once the cause is fixed.
	now = now.Add(minBackoff + time.Second)
	pve.cloneErr = nil
	pve.instantClone = true
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)
}

// One Proxmox node where every clone fails doesn't keep the pool from its size.
func TestVMNodePoolAvoidsFailingNode(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	pve.cloneErr = errors.New("no space left on device")
	r := newNodePoolReconciler(pve)
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	cic := readyConfig(t, pve, "avoid-config", nil)
	nodePool := validVMNodePool("avoid", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)

	first, err := pickNode(pveNodes(t, pve), v1alpha1.Placement{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	pve.badNode = first
	mustReconcile(t, r, nodePool.Name)
	if vms := getNodePool(t, nodePool.Name).Status.VMs; len(vms) != 0 {
		t.Fatalf("status.vms = %+v, want the clone to %s to fail", vms, first)
	}
	now = now.Add(minBackoff + time.Second)
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	got := getNodePool(t, nodePool.Name)
	if len(got.Status.VMs) != 1 || got.Status.VMs[0].Node == first {
		t.Fatalf("status.vms = %+v, want one VM on another node than %s", got.Status.VMs, first)
	}
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)

	// Every node failed: the one that failed first is next.
	nodes := pveNodes(t, pve)
	failed := map[string]time.Time{}
	for i, n := range nodes {
		failed[n.Node] = now.Add(-time.Duration(i) * time.Minute)
	}
	last := nodes[len(nodes)-1].Node
	if n, err := pickNode(nodes, v1alpha1.Placement{}, nil, failed, nil); err != nil || n != last {
		t.Errorf("pickNode = %s, %v; want %s", n, err, last)
	}
}

// A disk image that an old VM left behind blocks its VMID; the pool uses another one.
func TestVMNodePoolLeftoverDisk(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	others := map[int]bool{101: true}                                             // a container
	if err := takenByPools(context.Background(), k8sClient, others); err != nil { // those of other tests
		t.Fatal(err)
	}
	next, err := allocateVMID(context.Background(), pve, nil, others, nil)
	if err != nil {
		t.Fatal(err)
	}
	pve.leftover = next
	r := newNodePoolReconciler(pve)
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	cic := readyConfig(t, pve, "leftover-config", nil)
	nodePool := validVMNodePool("leftover", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	if n := pve.clones(); n != 1 || len(getNodePool(t, nodePool.Name).Status.VMs) != 0 {
		t.Fatalf("clones = %d, status.vms = %+v; want one clone that failed", n, getNodePool(t, nodePool.Name).Status.VMs)
	}
	now = now.Add(minBackoff + time.Second)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	got := getNodePool(t, nodePool.Name)
	if len(got.Status.VMs) != 1 || int(got.Status.VMs[0].VMID) == next {
		t.Fatalf("status.vms = %+v, want one VM with another VMID than %d", got.Status.VMs, next)
	}
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)

	// It is used again when no other is free.
	r2 := &VMIDRange{Min: next, Max: next + 1}
	taken, failed := map[int]bool{next + 1: true}, map[int]bool{next: true}
	if id, err := allocateVMID(context.Background(), pve, r2, taken, failed); err != nil || id != next {
		t.Errorf("allocateVMID = %d, %v; want %d", id, err, next)
	}
}

// A VM can be deleted at any moment of a pass. Proxmox then answers that the token has no
// permission, which must not count as an error.
func TestVMNodePoolVMDeletedDuringPass(t *testing.T) {
	for _, tc := range []struct {
		name, call string
		deleting   bool
	}{
		{"gone-config", "VMConfig %d", false},
		{"gone-status", "VMStatus %d", false},
		{"gone-deleting-config", "VMConfig %d", true},
		{"gone-deleting-status", "VMStatus %d", true},
		{"gone-deleting-shutdown", "Shutdown %d", true},
		{"gone-deleting-stop", "Power %d false", true},
		{"gone-deleting-delete", "DeleteVM %d", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.instantClone = true
			r := newNodePoolReconciler(pve)
			cic := readyConfig(t, pve, tc.name, nil)
			nodePool := validVMNodePool(tc.name, cic.Name)
			nodePool.Spec.Replicas = ptr(int32(1))
			create(t, nodePool)
			for range 5 {
				mustReconcile(t, r, tc.name)
			}
			got := getNodePool(t, tc.name)
			expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
			old := got.Status.VMs[0]
			if tc.deleting {
				if err := k8sClient.Delete(context.Background(), &got); err != nil {
					t.Fatal(err)
				}
			}
			if tc.call == "VMStatus %d" {
				pve.vms[int(old.VMID)].running = false // only then its status is read
			}

			hit := false
			pve.before = func(call string) {
				if !hit && call == fmt.Sprintf(tc.call, old.VMID) {
					hit = true
					delete(pve.vms, int(old.VMID))
				}
			}
			for range 6 {
				mustReconcile(t, r, tc.name)
				if tc.deleting {
					continue
				}
				for _, e := range getNodePool(t, tc.name).Status.VMs {
					if e.Phase == v1alpha1.VMPhaseFailed {
						t.Errorf("VM %s failed: %s", e.Name, e.Message)
					}
				}
			}
			if !hit {
				t.Fatalf("%q was never called:\n%s", tc.call, strings.Join(pve.calls, "\n"))
			}
			if tc.deleting {
				err := k8sClient.Get(context.Background(), client.ObjectKey{Name: tc.name}, &v1alpha1.VMNodePool{})
				if !apierrors.IsNotFound(err) {
					t.Errorf("the node pool still exists: %v", err)
				}
				return
			}
			got = getNodePool(t, tc.name)
			expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
			if got.Status.VMs[0].Name == old.Name {
				t.Errorf("VM %s wasn't replaced", old.Name)
			}
		})
	}
}

// A node pool only reads its own VMs, but still finds one whose tags were changed.
func TestVMNodePoolReadsOwnVMs(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "own-config", nil)
	for _, name := range []string{"own-a", "own-b", "own-c"} {
		nodePool := validVMNodePool(name, cic.Name)
		nodePool.Spec.Replicas = ptr(int32(2))
		create(t, nodePool)
		for range 5 {
			mustReconcile(t, r, name)
		}
		expectReady(t, getNodePool(t, name), metav1.ConditionTrue, v1alpha1.ReasonReady)
	}
	reads := func() (n int) {
		pve.calls = nil
		mustReconcile(t, r, "own-a")
		for _, c := range pve.calls {
			if strings.HasPrefix(c, "VMConfig") || strings.HasPrefix(c, "GuestNetworkInterfaces") {
				n++
			}
		}
		return n
	}
	if n := reads(); n != 4 {
		t.Errorf("%d reads of VMs, want 2 for each of the node pool's 2 VMs:\n%s", n, strings.Join(pve.calls, "\n"))
	}

	// The status is lost, for example with a backup, and someone changed the tags.
	got := getNodePool(t, "own-a")
	for _, e := range got.Status.VMs {
		pve.vms[int(e.VMID)].cfg["tags"] = managedTag + ";something"
	}
	want := got.Status.VMs[0].Name
	got.Status.VMs = nil
	if err := k8sClient.Status().Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, r, "own-a")
	if vms := getNodePool(t, "own-a").Status.VMs; len(vms) != 2 || !slices.ContainsFunc(vms, func(e v1alpha1.VMStatus) bool { return e.Name == want }) {
		t.Errorf("status.vms = %+v, want the 2 VMs from before", vms)
	}
}

func TestInParallel(t *testing.T) {
	var mu sync.Mutex
	running, most := 0, 0
	done := make([]bool, 40)
	inParallel(len(done), func(i int) {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		mu.Lock()
		running--
		done[i] = true
		mu.Unlock()
	})
	if slices.Contains(done, false) || running != 0 || most != parallelReads {
		t.Errorf("done = %v, still running %d, at most %d at a time; want all done, %d at a time", done, running, most, parallelReads)
	}
}

// The time to try again can come at any moment of a pass. It's never missed: that would
// leave the pool a VM short until the next resync.
func TestVMNodePoolRetryTimeDuringPass(t *testing.T) {
	pve := newFakeProxmox()
	pve.cloneErr = errors.New("clone failed")
	r := newNodePoolReconciler(pve)
	r.ResyncPeriod = 24 * time.Hour
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time {
		now = now.Add(100 * time.Millisecond) // each look at the clock takes a while
		return now
	}
	cic := readyConfig(t, pve, "retry-time-config", nil)
	nodePool := validVMNodePool("retry-time", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 2 {
		_, _ = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: nodePool.Name}})
	}
	if r.backoffs[nodePool.Name].until.IsZero() {
		t.Fatal("no wait after a failed clone")
	}
	for looks := range 30 {
		now = r.backoffs[nodePool.Name].until.Add(-time.Duration(looks)*100*time.Millisecond - 50*time.Millisecond)
		res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: nodePool.Name}})
		if err == nil && (res.RequeueAfter <= 0 || res.RequeueAfter > maxBackoff) {
			t.Errorf("the time comes after %d looks at the clock: checked again after %s, want at most %s", looks, res.RequeueAfter, maxBackoff)
		}
	}
}

// Nothing is changed on a new VM before its node sees its disks.
func TestVMNodePoolWaitsForDisks(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(pve *fakeProxmox, now *time.Time)
		at     string // a message while waiting, or "" for not waiting at all
		err    error
	}{
		"they show up":     {change: func(pve *fakeProxmox, _ *time.Time) { pve.staleStorage = false }, at: "to see the disk local-lvm:vm-"},
		"they never do":    {change: func(_ *fakeProxmox, now *time.Time) { *now = now.Add(diskWait) }, at: "to see the disk local-lvm:vm-"},
		"no right to list": {err: &proxmox.APIError{StatusCode: http.StatusForbidden, Message: "Permission check failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.instantClone, pve.staleStorage, pve.disksErr = true, true, tc.err
			r := newNodePoolReconciler(pve)
			now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
			r.Now = func() time.Time { return now }
			id := "disks-" + strings.ReplaceAll(name, " ", "-")
			cic := readyConfig(t, pve, id+"-config", nil)
			nodePool := validVMNodePool(id, cic.Name)
			nodePool.Spec.Replicas = ptr(int32(1))
			create(t, nodePool)
			for range 3 {
				mustReconcile(t, r, id)
			}
			if tc.at != "" {
				vms := getNodePool(t, id).Status.VMs
				if len(vms) != 1 || vms[0].Phase != v1alpha1.VMPhaseCreating || !strings.Contains(vms[0].Message, tc.at) {
					t.Fatalf("status.vms = %+v, want one waiting for its disks", vms)
				}
				for _, c := range pve.calls {
					if strings.HasPrefix(c, "UpdateVMConfig") || strings.HasPrefix(c, "ResizeDisk") {
						t.Errorf("%s before the disks were seen", c)
					}
				}
				tc.change(pve, &now)
			}
			for range 4 {
				mustReconcile(t, r, id)
			}
			expectReady(t, getNodePool(t, id), metav1.ConditionTrue, v1alpha1.ReasonReady)
		})
	}
}

// A node pool that is created again doesn't wait because of the failures of the old one.
func TestVMNodePoolRecreatedAfterFailure(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	pve.cloneErr = errors.New("no space left on device")
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "recreated-config", nil)
	for _, want := range []int{1, 2} {
		nodePool := validVMNodePool("recreated", cic.Name)
		nodePool.Spec.Replicas = ptr(int32(1))
		if err := k8sClient.Create(context.Background(), nodePool); err != nil {
			t.Fatal(err)
		}
		mustReconcile(t, r, nodePool.Name)
		if n := pve.clones(); n != want {
			t.Errorf("clones = %d, want %d", n, want)
		}
		if err := k8sClient.Delete(context.Background(), nodePool); err != nil {
			t.Fatal(err)
		}
		mustReconcile(t, r, nodePool.Name)
	}
}

// pveNodes returns the online Proxmox nodes.
func pveNodes(t *testing.T, pve *fakeProxmox) []proxmox.Resource {
	t.Helper()
	nodes, err := pve.Resources(context.Background(), proxmox.ResourceNode)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(nodes, func(n proxmox.Resource) bool { return n.Status != "online" })
}

func TestVMNodePoolAdoptsItsVMsOnly(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "adopt-config", nil)
	nodePool := validVMNodePool("adopt", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)

	// A configured, running VM of this node pool whose status was lost, and a look-alike
	// owned by another cluster.
	pve.vms[500] = &fakeVM{vmid: 500, node: "pve1", pool: testPool, running: true, cfg: proxmox.VMConfig{
		"name": "adopt-b2c4d", "tags": "pvekit;adopt", "cores": "2", "memory": "2048", "description": description(testCluster, "adopt", nil),
		"net0": "virtio=BC:24:11:00:01:F4,bridge=vmbr0",
	}}
	pve.vms[501] = &fakeVM{vmid: 501, node: "pve2", pool: testPool, running: true, cfg: proxmox.VMConfig{
		"name": "adopt-x7k2p", "tags": "pvekit;adopt", "description": description("other-cluster", "adopt", nil),
	}}

	mustReconcile(t, r, nodePool.Name)
	got := getNodePool(t, nodePool.Name)
	if len(got.Status.VMs) != 1 || got.Status.VMs[0].VMID != 500 || got.Status.VMs[0].Phase != v1alpha1.VMPhaseReady {
		t.Fatalf("status.vms = %+v, want only VM 500, Ready", got.Status.VMs)
	}
	if n := pve.clones(); n != 0 {
		t.Errorf("clones = %d, want 0: the adopted VM fills the pool", n)
	}
	if !pve.vms[501].running {
		t.Error("the other cluster's VM was touched")
	}
}

func TestVMNodePoolLimits(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "limits-config", nil)
	nodePool := validVMNodePool("limits", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(3))
	nodePool.Spec.Limits = &v1alpha1.Limits{Cores: ptr(int32(4))}
	create(t, nodePool)

	mustReconcile(t, r, nodePool.Name)
	got := getNodePool(t, nodePool.Name)
	if len(got.Status.VMs) != 2 {
		t.Errorf("status.vms = %d, want 2 (2 cores each, 4 cores allowed)", len(got.Status.VMs))
	}
	c := expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonLimitReached)
	if !strings.Contains(c.Message, "limits.cores 4 reached") {
		t.Errorf("Ready message = %q", c.Message)
	}
}

func TestVMNodePoolPlacementAndVMIDRange(t *testing.T) {
	pve := newFakeProxmox()
	// 8000 is taken by a VM the token can't see.
	pve.vms[8000] = &fakeVM{vmid: 8000, node: "pve1", hidden: true, cfg: proxmox.VMConfig{"name": "someone-else"}}
	r := newNodePoolReconciler(pve)
	r.VMIDs = &VMIDRange{Min: 8000, Max: 8005}
	cic := readyConfig(t, pve, "placement-config", nil)
	nodePool := validVMNodePool("placement", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	nodePool.Spec.Placement.Nodes = []string{"pve3"}
	create(t, nodePool)

	mustReconcile(t, r, nodePool.Name)
	got := getNodePool(t, nodePool.Name)
	if len(got.Status.VMs) != 1 || got.Status.VMs[0].VMID != 8001 || got.Status.VMs[0].Node != "pve3" {
		t.Fatalf("status.vms = %+v, want VMID 8001 on pve3", got.Status.VMs)
	}
	// pve3 has no template: the clone comes from pve1's, targeted at pve3.
	if c := pve.calls[len(pve.calls)-1]; !strings.Contains(c, "CloneVM 9000 -> 8001 on pve3") {
		t.Errorf("last call = %q, want a clone of 9000 to pve3", c)
	}
}

func TestParseVMIDRange(t *testing.T) {
	if r, err := ParseVMIDRange(""); r != nil || err != nil {
		t.Errorf(`ParseVMIDRange("") = %v, %v; want nil, nil`, r, err)
	}
	if r, err := ParseVMIDRange("8000-8999"); err != nil || r.Min != 8000 || r.Max != 8999 {
		t.Errorf("ParseVMIDRange(8000-8999) = %+v, %v", r, err)
	}
	for _, bad := range []string{"8000", "99-200", "9000-8000", "a-b"} {
		if _, err := ParseVMIDRange(bad); err == nil {
			t.Errorf("ParseVMIDRange(%q) succeeded", bad)
		}
	}
}

func TestBootDiskAndSizes(t *testing.T) {
	cfg := proxmox.VMConfig{"boot": "order=ide2;scsi0;net0", "ide2": "local:iso/x.iso,media=cdrom", "scsi0": "ceph:vm-1-disk-0,discard=on,size=64G"}
	disk, size, err := bootDisk(cfg)
	if err != nil || disk != "scsi0" || size != 64<<30 {
		t.Errorf("bootDisk = %s, %d, %v; want scsi0, 64Gi", disk, size, err)
	}
	if _, _, err := bootDisk(proxmox.VMConfig{}); err == nil {
		t.Error("bootDisk of an empty config succeeded")
	}
	if n, err := diskSize("x,size=3584M"); err != nil || n != 3584<<20 {
		t.Errorf("diskSize(3584M) = %d, %v", n, err)
	}
	if n, err := diskSize("x,size=1048576"); err != nil || n != 1<<20 {
		t.Errorf("diskSize(1048576) = %d, %v", n, err)
	}
}

// newNodePoolReconciler returns a VMNodePool reconciler on pve with a fake event recorder.
func newNodePoolReconciler(pve *fakeProxmox) *VMNodePoolReconciler {
	return &VMNodePoolReconciler{
		Client:        k8sClient,
		Reader:        k8sClient,
		Namespace:     testNamespace,
		Version:       "v0.0.0-test",
		Proxmox:       pve,
		Recorder:      events.NewFakeRecorder(100),
		Pool:          testPool,
		ClusterID:     testCluster,
		ServerVersion: func() (string, error) { return "v1.36.1+test", nil },
	}
}

// readyConfig creates a CloudInitConfig and reconciles it Ready against pve.
func readyConfig(t *testing.T, pve *fakeProxmox, name string, mutate func(*v1alpha1.CloudInitConfigSpec)) *v1alpha1.CloudInitConfig {
	t.Helper()
	cic := validCloudInitConfig(name)
	if mutate != nil {
		mutate(&cic.Spec)
	}
	create(t, cic)
	if err := reconcileOnce(t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}, name); err != nil {
		t.Fatal(err)
	}
	var got v1alpha1.CloudInitConfig
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &got); err != nil {
		t.Fatal(err)
	}
	if c := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("CloudInitConfig %s isn't Ready: %+v", name, got.Status.Conditions)
	}
	return &got
}

func mustReconcile(t *testing.T, r *VMNodePoolReconciler, name string) {
	t.Helper()
	if err := reconcileOnce(t, r, name); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
}

func getNodePool(t *testing.T, name string) v1alpha1.VMNodePool {
	t.Helper()
	var got v1alpha1.VMNodePool
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func expectReady(t *testing.T, nodePool v1alpha1.VMNodePool, status metav1.ConditionStatus, reason string) metav1.Condition {
	t.Helper()
	c := condition(t, nodePool.Status.Conditions, v1alpha1.ConditionReady)
	if c.Status != status || c.Reason != reason {
		t.Errorf("Ready = %s/%s (%s), want %s/%s", c.Status, c.Reason, c.Message, status, reason)
	}
	return c
}

// ownedVMs returns the VMIDs of the non-template VMs in the operator's pool.
func ownedVMs(pve *fakeProxmox) []int {
	var ids []int
	for id, v := range pve.vms {
		if !v.template && (v.pool == testPool || v.clonePool == testPool) {
			ids = append(ids, id)
		}
	}
	return ids
}

func drainEvents(r *VMNodePoolReconciler) string {
	rec := r.Recorder.(*events.FakeRecorder)
	var out []string
	for {
		select {
		case e := <-rec.Events:
			out = append(out, e)
		default:
			return strings.Join(out, "\n")
		}
	}
}

// setReady sets the Ready condition of a CloudInitConfig, as its reconciler would.
func setReady(t *testing.T, cic *v1alpha1.CloudInitConfig, ready bool) {
	t.Helper()
	c := metav1.Condition{Type: v1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonReady, Message: "ok"}
	if !ready {
		c.Status, c.Reason, c.Message = metav1.ConditionFalse, v1alpha1.ReasonTemplateNotFound, "template missing"
	}
	meta.SetStatusCondition(&cic.Status.Conditions, c)
	cic.Status.Templates = []v1alpha1.TemplateRef{{Node: "pve1", VMID: 9000}}
	if err := k8sClient.Status().Update(context.Background(), cic); err != nil {
		t.Fatal(err)
	}
}

var _ client.Object = &v1alpha1.VMNodePool{}

func TestVMNodePoolGuestAgent(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	now := time.Now()
	r.Now = func() time.Time { return now }
	cic := readyConfig(t, pve, "agent-config", func(s *v1alpha1.CloudInitConfigSpec) {
		s.InstallGuestAgent = ptr(false)
	})
	nodePool := validVMNodePool("agent", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)

	// A token without the agent privilege: the message says what to grant.
	pve.agentErr = &proxmox.APIError{StatusCode: http.StatusForbidden, Message: "Permission check failed (/vms/100, VM.Monitor)"}
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	got := getNodePool(t, nodePool.Name)
	e := got.Status.VMs[0]
	if e.Phase != v1alpha1.VMPhaseStarting || !strings.Contains(e.Message, "grant VM.Monitor (Proxmox VE 8) or VM.GuestAgent.Audit (9)") {
		t.Errorf("VM = %s (%s), want Starting with the privilege to grant", e.Phase, e.Message)
	}
	iso := string(pve.isos[e.Node+"/local:iso/pvekit-"+e.Name+".iso"])
	if strings.Contains(iso, "qemu-guest-agent") {
		t.Error("installGuestAgent: false still installs the agent")
	}

	// No answer for VMReadyTimeout: Failed, with a hint, and checked less often.
	pve.agentErr = nil
	pve.agentDown = true
	now = now.Add(DefaultVMReadyTimeout + time.Minute)
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: nodePool.Name}})
	if err != nil {
		t.Fatal(err)
	}
	got = getNodePool(t, nodePool.Name)
	e = got.Status.VMs[0]
	if e.Phase != v1alpha1.VMPhaseFailed || !strings.Contains(e.Message, "is qemu-guest-agent installed") || res.RequeueAfter != failedRequeue {
		t.Errorf("VM = %s (%s), requeue %s; want Failed with a hint, requeue %s", e.Phase, e.Message, res.RequeueAfter, failedRequeue)
	}
	expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonVMFailed)

	// The agent comes up late: the VM recovers.
	pve.agentDown = false
	mustReconcile(t, r, nodePool.Name)
	got = getNodePool(t, nodePool.Name)
	if e := got.Status.VMs[0]; e.Phase != v1alpha1.VMPhaseReady || len(e.Addresses) != 2 {
		t.Errorf("VM = %s %v, want Ready with 2 addresses", e.Phase, e.Addresses)
	}

	// A Ready VM whose agent stops answering keeps its phase and addresses.
	pve.agentDown = true
	mustReconcile(t, r, nodePool.Name)
	if e := getNodePool(t, nodePool.Name).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseReady || len(e.Addresses) != 2 {
		t.Errorf("VM = %s %v, want still Ready with its addresses", e.Phase, e.Addresses)
	}
}

// A guest can answer anything; only plain addresses go into the status, from where
// HostConfigs use them.
func TestVMNodePoolGuestReportsOddAddresses(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	pve.guestIPs = []string{"2001:db8::1%{{ 7 * 7 }}", "2001:db8::1%eth0", "192.0.2.1; id", "ff02::1", "0.0.0.0", "", "vm.example.com"}
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "odd-config", nil)
	nodePool := validVMNodePool("odd", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	vms := getNodePool(t, nodePool.Name).Status.VMs
	if len(vms) != 1 || len(vms[0].Addresses) != 0 || vms[0].Phase == v1alpha1.VMPhaseReady {
		t.Fatalf("status.vms = %+v, want one VM that isn't Ready, without addresses", vms)
	}

	pve.guestIPs = append(pve.guestIPs, "192.0.2.7", "2001:db8::7")
	mustReconcile(t, r, nodePool.Name)
	vms = getNodePool(t, nodePool.Name).Status.VMs
	if want := []string{"192.0.2.7", "2001:db8::7"}; len(vms) != 1 || !slices.Equal(vms[0].Addresses, want) {
		t.Errorf("status.vms = %+v, want the addresses %v", vms, want)
	}

	// However many it reports, the status stays small.
	for i := range 5000 {
		pve.guestIPs = append(pve.guestIPs, fmt.Sprintf("2001:db8:1::%x", i))
	}
	mustReconcile(t, r, nodePool.Name)
	vms = getNodePool(t, nodePool.Name).Status.VMs
	if len(vms) != 1 || len(vms[0].Addresses) != maxAddresses || vms[0].Addresses[0] != "192.0.2.7" {
		t.Errorf("%d addresses in the status, want %d and IPv4 first", len(vms[0].Addresses), maxAddresses)
	}
}

func TestMacOf(t *testing.T) {
	for in, want := range map[string]string{
		"virtio=BC:24:11:2C:0E:D1,bridge=vmbr0,tag=70": "BC:24:11:2C:0E:D1",
		"model=virtio,macaddr=BC:24:11:00:00:01":       "BC:24:11:00:00:01",
		"virtio,bridge=vmbr0":                          "",
	} {
		if got := macOf(in); got != want {
			t.Errorf("macOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// On slow storage each task outlives the pass that started it. The operator follows it
// instead of starting the next step or the same one again.
func TestVMNodePoolSlowStorage(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone, pve.slow = true, true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "slow-config", nil)
	nodePool := validVMNodePool("slow", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	nodePool.Spec.VM.DiskSize = ptr(resource.MustParse("10Gi"))
	create(t, nodePool)
	mustReconcile(t, r, nodePool.Name)

	// passes runs three passes and checks that the VM waits for one call, made once.
	passes := func(step, call string, calls int) {
		t.Helper()
		for range 3 {
			mustReconcile(t, r, nodePool.Name)
		}
		got := getNodePool(t, nodePool.Name)
		e := got.Status.VMs[0]
		if e.Phase == v1alpha1.VMPhaseFailed || e.Message != step {
			t.Errorf("VM = %s (%s), want waiting for %q", e.Phase, e.Message, step)
		}
		if n := pve.count(call); n != calls {
			t.Errorf("%s: %d calls of %s, want %d", step, n, call, calls)
		}
		if c := expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonProvisioning); got.DeletionTimestamp == nil && !strings.Contains(c.Message, step) {
			t.Errorf("Ready message = %q, want the step %q", c.Message, step)
		}
	}
	passes("configuring the VM", "UpdateVMConfig", 1)
	if n := pve.count("ResizeDisk"); n != 0 {
		t.Errorf("%d resizes while the configuration still changes, want 0", n)
	}
	pve.completeTasks("OK")
	passes("growing the boot disk", "ResizeDisk", 1)
	pve.completeTasks("OK")
	passes("attaching the cloud-init ISO", "UpdateVMConfig", 2)
	pve.completeTasks("OK")
	passes("starting the VM for the first time", "Power", 1)

	// The start failed after all: the VM is Failed and says why.
	for _, v := range pve.vms {
		if !v.template {
			v.running = false
		}
	}
	pve.completeTasks("not enough memory")
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: nodePool.Name}}); err == nil {
		t.Error("a failed start isn't retried with backoff")
	}
	if e := getNodePool(t, nodePool.Name).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseFailed || !strings.Contains(e.Message, "starting the VM for the first time: proxmox task failed: not enough memory") {
		t.Errorf("VM = %s (%s), want Failed with the task's error", e.Phase, e.Message)
	}
	mustReconcile(t, r, nodePool.Name)
	pve.completeTasks("OK")
	mustReconcile(t, r, nodePool.Name)
	got := getNodePool(t, nodePool.Name)
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)

	// Deleting follows the stop before it destroys the VM.
	if err := k8sClient.Delete(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	if n := pve.count("DeleteVM"); n != 0 {
		t.Errorf("%d deletions while the VM still stops, want 0", n)
	}
	pve.completeTasks("OK")
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	if len(ownedVMs(pve)) != 0 || len(pve.isos) != 0 || pve.count("DeleteVM") != 1 {
		t.Errorf("left behind: VMs %v, ISOs %d; %d deletions, want 1", ownedVMs(pve), len(pve.isos), pve.count("DeleteVM"))
	}
}

// A request that times out may still have worked: the VM isn't Failed, and the next
// pass goes on from what Proxmox shows.
func TestVMNodePoolRequestTimeout(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	pve.updateErr = fmt.Errorf("proxmox: %w", context.DeadlineExceeded)
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "timeout-config", nil)
	nodePool := validVMNodePool("timeout", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 2 {
		mustReconcile(t, r, nodePool.Name)
	}
	got := getNodePool(t, nodePool.Name)
	if e := got.Status.VMs[0]; e.Phase != v1alpha1.VMPhaseCreating || !strings.Contains(e.Message, "Proxmox is busy") {
		t.Errorf("VM = %s (%s), want Creating while Proxmox is busy", e.Phase, e.Message)
	}
	pve.updateErr = nil
	for range 2 {
		mustReconcile(t, r, nodePool.Name)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)
}

// With MaxNewVMs 1, a VM is only created once the one before it is up.
func TestVMNodePoolMaxNewVMs(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone, pve.agentDown = true, true
	r := newNodePoolReconciler(pve)
	r.MaxNewVMs = 1
	cic := readyConfig(t, pve, "one-config", nil)
	nodePool := validVMNodePool("one", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(2))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	if n := pve.clones(); n != 1 {
		t.Fatalf("clones = %d while the first VM boots, want 1", n)
	}
	pve.agentDown = false
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: nodePool.Name}})
	if err != nil || res.RequeueAfter != busyRequeue {
		t.Errorf("requeue after %s, %v once the first VM is up; want %s for the second", res.RequeueAfter, err, busyRequeue)
	}
	for range 5 {
		mustReconcile(t, r, nodePool.Name)
	}
	if n := pve.clones(); n != 2 {
		t.Errorf("clones = %d after the first VM is up, want 2", n)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)
}

func TestVMNodePoolNames(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "names-config", nil)
	nodePool := validVMNodePool("names", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(3))
	nodePool.Spec.VMNames = []string{"db-1", "worker-4", "worker-5"}
	nodePool.Spec.VMNamePrefix = "worker"
	// Another VM of the operator already has the first name.
	pve.vms[500] = &fakeVM{vmid: 500, node: "pve1", pool: testPool, cfg: proxmox.VMConfig{"name": "db-1"}}
	create(t, nodePool)
	names := func() []string {
		t.Helper()
		for range 4 {
			mustReconcile(t, r, nodePool.Name)
		}
		got := getNodePool(t, nodePool.Name)
		expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
		var out []string
		for _, e := range got.Status.VMs {
			out = append(out, e.Name)
		}
		return out
	}

	got := names()
	generated := slices.DeleteFunc(slices.Clone(got), func(n string) bool { return n == "worker-4" || n == "worker-5" })
	if len(got) != 3 || len(generated) != 1 || !strings.HasPrefix(generated[0], "worker-") || len(generated[0]) != len("worker-xxxxx") {
		t.Fatalf("names = %v, want worker-4, worker-5 and worker-xxxxx", got)
	}
	// A VM that disappears is replaced under the same name.
	for id, v := range pve.vms {
		if v.cfg["name"] == "worker-4" {
			delete(pve.vms, id)
		}
	}
	if again := names(); !slices.Equal(again, got) {
		t.Errorf("names after a replacement = %v, want %v", again, got)
	}
	// The status is lost: VMs are found by their description, not their name.
	np := getNodePool(t, nodePool.Name)
	np.Status.VMs = nil
	if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
	if again := names(); !slices.Equal(again, got) {
		t.Errorf("names after losing the status = %v, want %v", again, got)
	}
}

// A VM that gets the name of an earlier one doesn't boot with that VM's cloud-init ISO.
func TestVMNodePoolReplacesOldISO(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "old-iso-config", nil)
	nodePool := validVMNodePool("old-iso", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	nodePool.Spec.VMNames = []string{"reused"}
	nodePool.Spec.Placement.Nodes = []string{"pve1"}
	create(t, nodePool)
	volume := "pve1/" + isoVolume(cic.Spec.ISOStorage, "reused")
	pve.isos[volume] = []byte("left behind")
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)
	if data, ok := pve.isos[volume]; !ok || string(data) == "left behind" {
		t.Error("the VM booted with the ISO an earlier VM left behind")
	}
}

// A VM's cloud-init ISO doesn't outlive it, also when someone else deletes the VM or when
// another replica takes over in the middle of deleting it.
func TestVMNodePoolLeavesNoISOs(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "no-isos-config", nil)
	nodePool := validVMNodePool("no-isos", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	reconcile := func() {
		t.Helper()
		for range 5 {
			mustReconcile(t, r, nodePool.Name)
		}
	}
	reconcile()

	// Deleted by hand: the ISO left is that of the replacement.
	old := getNodePool(t, nodePool.Name).Status.VMs[0]
	delete(pve.vms, int(old.VMID))
	reconcile()
	e := getNodePool(t, nodePool.Name).Status.VMs[0]
	if _, ok := pve.isos[e.Node+"/"+isoVolume("local", e.Name)]; !ok || len(pve.isos) != 1 || e.Name == old.Name {
		t.Errorf("VM = %s, before %s; ISOs = %v", e.Name, old.Name, slices.Collect(maps.Keys(pve.isos)))
	}

	// Also while the config isn't Ready, for example without its template.
	setReady(t, cic, false)
	delete(pve.vms, int(e.VMID))
	reconcile()
	if len(pve.isos) != 0 {
		t.Errorf("ISOs = %v while the config isn't Ready, want none", slices.Collect(maps.Keys(pve.isos)))
	}
	setReady(t, cic, true)
	reconcile()

	// The status says that a VM is being deleted before anything happens to it.
	var phase v1alpha1.VMPhase
	pve.onStop = func(int) { phase = getNodePool(t, nodePool.Name).Status.VMs[0].Phase }
	got := getNodePool(t, nodePool.Name)
	got.Spec.Replicas = ptr(int32(0))
	if err := k8sClient.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, r, nodePool.Name)
	if phase != v1alpha1.VMPhaseDeleting {
		t.Errorf("the status said %s when the VM was stopped, want Deleting", phase)
	}
	drainEvents(r)
	r = newNodePoolReconciler(pve) // another replica
	reconcile()
	if events := drainEvents(r); len(pve.isos) != 0 || strings.Contains(events, "VMDisappeared") {
		t.Errorf("ISOs = %d after the takeover; events:\n%s", len(pve.isos), events)
	}
}

// Proxmox's list of VMs shows a VM as stopped for some seconds after its start. It isn't
// started again, and it is stopped before it's deleted.
func TestVMNodePoolOldVMList(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	pve.oldList = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "old-list-config", nil)
	nodePool := validVMNodePool("old-list", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 5 {
		mustReconcile(t, r, nodePool.Name)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)
	if n := pve.count("Power"); n != 1 {
		t.Errorf("the VM was started %d times, want once", n)
	}

	got := getNodePool(t, nodePool.Name)
	got.Spec.Replicas = ptr(int32(0))
	if err := k8sClient.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	if n := pve.count("Power"); n != 2 || len(ownedVMs(pve)) != 0 {
		t.Errorf("%d starts and stops and %d VMs left after scaling down, want 2 and none", n, len(ownedVMs(pve)))
	}
}

// A VM that is powered off long after its creation is started again. Its timeout counts
// from that start.
func TestVMNodePoolRestart(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "restart-config", nil)
	nodePool := validVMNodePool("restart", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)

	// Changes meanwhile are for new VMs only.
	got := getNodePool(t, nodePool.Name)
	got.Spec.VM.DiskSize = ptr(resource.MustParse("500Gi"))
	if err := k8sClient.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		mustReconcile(t, r, nodePool.Name)
	}
	resizes := pve.count("ResizeDisk")

	later := time.Now().Add(24 * time.Hour)
	r.Now = func() time.Time { return later }
	pve.agentDown = true
	for _, v := range pve.vms {
		if !v.template {
			v.running = false
		}
	}
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	if e := getNodePool(t, nodePool.Name).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseStarting || pve.count("Power") != 2 {
		t.Errorf("VM = %s (%s) after %d starts, want Starting after 2", e.Phase, e.Message, pve.count("Power"))
	}
	if n := pve.count("ResizeDisk") - resizes; n != 0 {
		t.Errorf("the disk of a VM that already ran was resized %d times", n)
	}
	later = later.Add(DefaultVMReadyTimeout + time.Minute)
	mustReconcile(t, r, nodePool.Name)
	if e := getNodePool(t, nodePool.Name).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseFailed {
		t.Errorf("VM = %s (%s) after the timeout, want Failed", e.Phase, e.Message)
	}
	mustReconcile(t, r, nodePool.Name)
	if got := strings.Count(drainEvents(r), "VMFailed"); got != 1 {
		t.Errorf("%d VMFailed events, want 1", got)
	}
	pve.agentDown = false
	mustReconcile(t, r, nodePool.Name)
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)
}

// A Proxmox node that is online but hangs holds up only its own VMs, also when they belong
// to another node pool.
func TestVMNodePoolNodeHangs(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "hangs-config", nil)
	pools := map[string]string{}
	for _, name := range []string{"hangs-a", "hangs-b"} {
		nodePool := validVMNodePool(name, cic.Name)
		nodePool.Spec.Replicas = ptr(int32(1))
		create(t, nodePool)
		for range 4 {
			mustReconcile(t, r, name)
		}
		got := getNodePool(t, name)
		expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
		pools[got.Status.VMs[0].Node] = name
		pve.nodes[1].Mem = 30 << 30 // pve2 is full, so the next VM goes to pve1
	}
	if len(pools) != 2 {
		t.Fatalf("the VMs share a node: %v", pools)
	}

	for hangs, name := range pools {
		pve.hangs = hangs
		pve.calls = nil
		for _, other := range pools {
			mustReconcile(t, r, other)
			got := getNodePool(t, other)
			if other != name {
				expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
				continue
			}
			c := expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonProxmoxNodeOffline)
			if !strings.Contains(c.Message, "Proxmox node "+hangs+" doesn't answer") || got.Status.VMs[0].Phase != v1alpha1.VMPhaseReady {
				t.Errorf("message = %q, phase = %s", c.Message, got.Status.VMs[0].Phase)
			}
		}
		pve.hangs = ""
		mustReconcile(t, r, name)
		expectReady(t, getNodePool(t, name), metav1.ConditionTrue, v1alpha1.ReasonReady)
	}
}

// VMs on an offline Proxmox node wait for it; the others go on.
func TestVMNodePoolOfflineNode(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "offline-config", nil)
	nodePool := validVMNodePool("offline", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(3))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionTrue, v1alpha1.ReasonReady)

	pve.nodes[0].Status = "offline" // pve1, which also has a template
	mustReconcile(t, r, nodePool.Name)
	got := getNodePool(t, nodePool.Name)
	c := expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonProxmoxNodeOffline)
	if !strings.Contains(c.Message, "2/3 VMs ready") || !strings.Contains(c.Message, "Proxmox node pve1 is offline") || len(got.Status.VMs) != 3 {
		t.Errorf("message = %q with %d VMs", c.Message, len(got.Status.VMs))
	}
	if e := drainEvents(r); !strings.Contains(e, "Warning ProxmoxNodeOffline") {
		t.Errorf("no event about the offline node: %s", e)
	}

	got.Spec.Replicas = ptr(int32(4))
	if err := k8sClient.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	got = getNodePool(t, nodePool.Name)
	if c := expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonProxmoxNodeOffline); !strings.Contains(c.Message, "3/4 VMs ready") {
		t.Errorf("message = %q, want the new VM ready", c.Message)
	}

	// Deleting waits for the node too, and finishes once it's back.
	if err := k8sClient.Delete(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		mustReconcile(t, r, nodePool.Name)
	}
	if n := len(ownedVMs(pve)); n != 1 {
		t.Errorf("%d VMs left while pve1 is offline, want its one", n)
	}
	pve.nodes[0].Status = "online"
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	if n := len(ownedVMs(pve)); n != 0 {
		t.Errorf("%d VMs left behind", n)
	}
}

// A VM that is deleted after Proxmox accepted to start it is replaced too. A task that
// fails for a VM that still exists is a failure, whatever its error says.
func TestVMNodePoolVMGoneDuringTask(t *testing.T) {
	for _, tc := range []struct {
		name string
		gone bool
	}{{"gone-task", true}, {"failed-task", false}} {
		t.Run(tc.name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.instantClone = true
			r := newNodePoolReconciler(pve)
			cic := readyConfig(t, pve, tc.name, nil)
			nodePool := validVMNodePool(tc.name, cic.Name)
			nodePool.Spec.Replicas = ptr(int32(1))
			create(t, nodePool)
			for range 5 {
				mustReconcile(t, r, tc.name)
			}
			old := getNodePool(t, tc.name).Status.VMs[0]

			started := false
			pve.vms[int(old.VMID)].running = false // so the operator starts it
			pve.startExit = func(vmid int) string {
				started = true
				pve.startExit = nil
				pve.vms[vmid].running = false
				if tc.gone {
					delete(pve.vms, vmid)
				}
				return fmt.Sprintf("Configuration file 'nodes/%s/qemu-server/%d.conf' does not exist", old.Node, vmid)
			}
			err := reconcileOnce(t, r, tc.name)
			if !started {
				t.Fatalf("the VM wasn't started:\n%s", strings.Join(pve.calls, "\n"))
			}
			e := getNodePool(t, tc.name).Status.VMs[0]
			if failed := err != nil || e.Phase == v1alpha1.VMPhaseFailed; failed == tc.gone {
				t.Fatalf("error %v, VM %+v; want a failure: %v", err, e, !tc.gone)
			}
			if !tc.gone {
				return
			}
			for range 6 {
				mustReconcile(t, r, tc.name)
			}
			got := getNodePool(t, tc.name)
			expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
			if got.Status.VMs[0].Name == old.Name {
				t.Errorf("VM %s wasn't replaced", old.Name)
			}
		})
	}
}

// deletedNodePool returns a node pool with two VMs that is being deleted.
func deletedNodePool(t *testing.T, r *VMNodePoolReconciler, pve *fakeProxmox, name string) {
	t.Helper()
	pve.instantClone = true
	cic := readyConfig(t, pve, name, nil)
	nodePool := validVMNodePool(name, cic.Name)
	nodePool.Spec.Replicas = ptr(int32(2))
	create(t, nodePool)
	for range 6 {
		mustReconcile(t, r, name)
	}
	got := getNodePool(t, name)
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
	if err := k8sClient.Delete(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
}

// Ceph can't list its disks while it removes one, and Proxmox lists them to destroy a VM.
// So VMs on the same storage are destroyed one after another.
func TestVMNodePoolDestroysOneByOne(t *testing.T) {
	pve := newFakeProxmox()
	pve.slowDisks = true
	r := newNodePoolReconciler(pve)
	deletedNodePool(t, r, pve, "one-by-one")
	for left := 2; left > 0; left-- {
		for range 4 {
			mustReconcile(t, r, "one-by-one")
		}
		if n := pve.count("DeleteVM"); n != 3-left {
			t.Fatalf("%d deletions with %d VMs left, want %d", n, left, 3-left)
		}
		if left == 2 {
			var messages []string
			for _, e := range getNodePool(t, "one-by-one").Status.VMs {
				messages = append(messages, e.Message)
			}
			if all := strings.Join(messages, "; "); !strings.Contains(all, "deleting the VM") || !strings.Contains(all, "waiting until the disks of VM") {
				t.Errorf("messages = %q, want one VM being deleted and one waiting", all)
			}
		}
		pve.completeDestroys()
	}
	for range 3 {
		mustReconcile(t, r, "one-by-one")
	}
	if len(ownedVMs(pve)) != 0 || len(pve.isos) != 0 {
		t.Errorf("left behind: VMs %v, %d ISOs", ownedVMs(pve), len(pve.isos))
	}
	if len(r.destroys) != 0 {
		t.Errorf("destroys = %v, want none remembered", r.destroys)
	}
}

// VMs on other storages don't wait, nor for a task that Proxmox can't tell about.
func TestStorageBusy(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	disks := func(storage string) map[string][]string {
		return map[string][]string{storage: {storage + ":vm-1-disk-0"}}
	}
	r.destroys = map[int]destroy{200: {upid: "running", disks: disks("ceph")}, 201: {upid: "done", disks: disks("nfs")}, 202: {upid: "forgotten", disks: disks("lvm")}}
	pve.tasks["running"] = proxmox.TaskStatus{Status: "running"}
	pve.tasks["done"] = proxmox.TaskStatus{Status: "stopped", ExitStatus: "OK"}
	p := &pass{VMNodePoolReconciler: r}
	for _, tc := range []struct {
		vmid    int
		storage string
		want    bool
	}{{300, "ceph", true}, {200, "ceph", false}, {300, "nfs", false}, {300, "lvm", false}, {300, "local", false}} {
		if other, busy := p.storageBusy(context.Background(), tc.vmid, disks(tc.storage)); busy != tc.want || (busy && other != 200) {
			t.Errorf("storageBusy(%d, %s) = %d, %v; want %v", tc.vmid, tc.storage, other, busy, tc.want)
		}
	}

	// A task that was done isn't asked about again, however many VMs are still to be deleted.
	// One that couldn't be read is.
	pve.tasks["done"] = proxmox.TaskStatus{Status: "running"}
	pve.tasks["forgotten"] = proxmox.TaskStatus{Status: "running"}
	if _, busy := p.storageBusy(context.Background(), 300, disks("nfs")); busy {
		t.Error("a deletion that was done is asked about again")
	}
	if other, busy := p.storageBusy(context.Background(), 300, disks("lvm")); !busy || other != 202 {
		t.Error("a deletion that couldn't be read isn't asked about again")
	}
	// When Proxmox failed to destroy the VM, it's destroyed again, by another task.
	r.destroys[201] = destroy{upid: "done", disks: disks("nfs")}
	if other, busy := p.storageBusy(context.Background(), 300, disks("nfs")); !busy || other != 201 {
		t.Error("the second attempt at a deletion isn't waited for")
	}
}

// Something else can keep the storage busy too. The operator tries again, and it's an error
// once Proxmox keeps refusing.
func TestVMNodePoolDestroyRefused(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	now := time.Now()
	r.Now = func() time.Time { return now }
	deletedNodePool(t, r, pve, "refused")
	pve.busyDisks = true
	for range 5 {
		mustReconcile(t, r, "refused")
	}
	for _, e := range getNodePool(t, "refused").Status.VMs {
		if !strings.Contains(e.Message, "listing images failed") {
			t.Errorf("message = %q, want Proxmox's error", e.Message)
		}
	}
	now = now.Add(destroyPatience)
	if err := reconcileOnce(t, r, "refused"); err == nil || !strings.Contains(err.Error(), "listing images failed") {
		t.Errorf("error = %v after %s, want Proxmox's", err, destroyPatience)
	}
	pve.busyDisks = false
	for range 3 {
		mustReconcile(t, r, "refused")
	}
	if len(ownedVMs(pve)) != 0 || len(pve.isos) != 0 {
		t.Errorf("left behind: VMs %v, %d ISOs", ownedVMs(pve), len(pve.isos))
	}
}

// Kubernetes rejects events and conditions whose text is too long. With many VMs on a
// Proxmox node that is offline, both must still be stored.
func TestVMNodePoolManyVMsOffline(t *testing.T) {
	for _, vms := range []int{30, 700} {
		name := fmt.Sprintf("offline-%d", vms)
		t.Run(name, func(t *testing.T) {
			pve := newFakeProxmox()
			r := newNodePoolReconciler(pve)
			cic := readyConfig(t, pve, name, nil)
			nodePool := validVMNodePool(name, cic.Name)
			nodePool.Spec.Replicas = ptr(int32(vms))
			create(t, nodePool)
			for i := range vms {
				e := v1alpha1.VMStatus{Name: fmt.Sprintf("%s-vm%04d", name, i), VMID: int32(1000 + i), Node: "pve1", Phase: v1alpha1.VMPhaseReady}
				nodePool.Status.VMs = append(nodePool.Status.VMs, e)
				pve.vms[int(e.VMID)] = &fakeVM{vmid: int(e.VMID), node: "pve1", pool: testPool, running: true, cfg: proxmox.VMConfig{"name": e.Name}}
			}
			if err := k8sClient.Status().Update(context.Background(), nodePool); err != nil {
				t.Fatal(err)
			}
			pve.nodes[0].Status = "offline"
			mustReconcile(t, r, nodePool.Name)

			c := expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionFalse, v1alpha1.ReasonProxmoxNodeOffline)
			if !strings.Contains(c.Message, name+"-vm0000: Proxmox node pve1 is offline") || !strings.Contains(c.Message, fmt.Sprintf("and %d more", vms-10)) {
				t.Errorf("message = %q, want the first VMs and how many more there are", c.Message)
			}
			_, note, ok := strings.Cut(drainEvents(r), "Warning ProxmoxNodeOffline ")
			if !ok {
				t.Fatal("no event about the offline node")
			}
			err := k8sClient.Create(context.Background(), &eventsv1.Event{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, EventTime: metav1.NowMicro(), Type: warning, Reason: c.Reason, Action: c.Reason,
				Note: strings.TrimSpace(note), ReportingController: "test", ReportingInstance: "test",
				Regarding: corev1.ObjectReference{Kind: "VMNodePool", Name: nodePool.Name},
			})
			if err != nil {
				t.Errorf("Kubernetes doesn't accept the event: %.300s", err)
			}
		})
	}
}

// On slow storage, a node pool with many VMs doesn't hold up the others for each of its tasks.
func TestVMNodePoolBoundedWaits(t *testing.T) {
	const vms = 8
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	r.MaxNewVMs = vms
	now := time.Now()
	r.Now = func() time.Time { return now }
	cic := readyConfig(t, pve, "bounded", nil)
	nodePool := validVMNodePool("bounded", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(vms))
	create(t, nodePool)
	for range 5 {
		mustReconcile(t, r, nodePool.Name)
	}
	got := getNodePool(t, nodePool.Name)
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)

	pve.slow = true
	pve.onWait = func(d time.Duration) { now = now.Add(d) }
	if err := k8sClient.Delete(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	start := now
	mustReconcile(t, r, nodePool.Name)
	if took := now.Sub(start); took != taskWait {
		t.Errorf("a pass over %d VMs waited %s for tasks, want %s", vms, took, taskWait)
	}
	if n := pve.count("Power"); n != 2*vms {
		t.Errorf("%d starts and stops, want %d: every VM is stopped in the first pass", n, 2*vms)
	}
	for range 2 + vms {
		pve.completeTasks("OK")
		mustReconcile(t, r, nodePool.Name)
	}
	if len(ownedVMs(pve)) != 0 || len(pve.isos) != 0 {
		t.Errorf("left behind: VMs %v, %d ISOs", ownedVMs(pve), len(pve.isos))
	}
}

// A VM that has an address is shut down before it's destroyed, so that it gives the address
// back. One that never reported an address is powered off at once.
func TestVMNodePoolShutsDownVMs(t *testing.T) {
	for _, tc := range []struct {
		name      string
		agentDown bool
		shutdowns int
	}{{"shutdown-ready", false, 1}, {"shutdown-starting", true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			pve := newFakeProxmox()
			pve.instantClone, pve.agentDown = true, tc.agentDown
			r := newNodePoolReconciler(pve)
			cic := readyConfig(t, pve, tc.name, nil)
			nodePool := validVMNodePool(tc.name, cic.Name)
			nodePool.Spec.Replicas = ptr(int32(1))
			create(t, nodePool)
			for range 5 {
				mustReconcile(t, r, tc.name)
			}
			got := getNodePool(t, tc.name)
			if has := len(got.Status.VMs[0].Addresses) > 0; has == tc.agentDown {
				t.Fatalf("addresses = %v", got.Status.VMs[0].Addresses)
			}
			if err := k8sClient.Delete(context.Background(), &got); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				mustReconcile(t, r, tc.name)
			}
			if n := pve.count("Shutdown"); n != tc.shutdowns {
				t.Errorf("%d shutdowns, want %d", n, tc.shutdowns)
			}
			if left := ownedVMs(pve); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

// When a VM stays without an answer for long, its message names a missing address.
func TestVMNodePoolNamesMissingAddress(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone, pve.agentDown = true, true
	r := newNodePoolReconciler(pve)
	now := time.Now()
	r.Now = func() time.Time { return now }
	cic := readyConfig(t, pve, "no-address-config", nil)
	nodePool := validVMNodePool("no-address", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 5 {
		mustReconcile(t, r, nodePool.Name)
	}
	message := func() string { return getNodePool(t, nodePool.Name).Status.VMs[0].Message }
	if got := message(); got != "waiting for the QEMU guest agent to start" {
		t.Errorf("message at first = %q", got)
	}
	now = now.Add(addressPatience + time.Minute)
	mustReconcile(t, r, nodePool.Name)
	if got := message(); !strings.Contains(got, "DHCP") {
		t.Errorf("message later = %q, want it to name DHCP", got)
	}
}
