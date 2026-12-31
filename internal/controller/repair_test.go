package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// startRepairing is a node pool of n VMs, each with a node, that repairs unhealthy ones.
func startRepairing(t *testing.T, name string, n int32, mutate func(*v1alpha1.VMNodePoolSpec)) *replacing {
	t.Helper()
	s := startReplacing(t, name, n, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.Disruption.Outdated = v1alpha1.OutdatedKeep
		spec.Repair = &v1alpha1.Repair{}
		if mutate != nil {
			mutate(spec)
		}
	})
	s.pve.mu.Lock()
	s.pve.calls = nil
	s.pve.mu.Unlock()
	return s
}

// nodeReadyIs changes whether the node of a VM is Ready.
func nodeReadyIs(t *testing.T, name string, status corev1.ConditionStatus) {
	t.Helper()
	node := getNode(t, name)
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: status}}
	if err := k8sClient.Status().Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
}

func getNode(t *testing.T, name string) *corev1.Node {
	t.Helper()
	var node corev1.Node
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &node); err != nil {
		t.Fatal(err)
	}
	return &node
}

func (s *replacing) vm(name string) *v1alpha1.VMStatus {
	s.t.Helper()
	vms := getNodePool(s.t, s.name).Status.VMs
	if i := slices.IndexFunc(vms, func(e v1alpha1.VMStatus) bool { return e.Name == name }); i >= 0 {
		return &vms[i]
	}
	return nil
}

func (s *replacing) repairs() string {
	s.t.Helper()
	c := meta.FindStatusCondition(getNodePool(s.t, s.name).Status.Conditions, v1alpha1.ConditionRepairing)
	if c == nil {
		return ""
	}
	return string(c.Status) + " " + c.Reason + ": " + c.Message
}

// expect checks how often VMs were restarted since the start, and how many are gone.
func (s *replacing) expect(what string, restarts, gone int) {
	s.t.Helper()
	if got, left := s.pve.count("Shutdown"), s.left(); got != restarts || s.n-left != gone {
		s.t.Fatalf("%s: %d shutdown(s), %d VM(s) gone, want %d and %d; the condition: %s", what, got, s.n-left, restarts, gone, s.repairs())
	}
}

// A restart helps: the VM stays. When it breaks again soon, it is replaced at once; after a
// quiet hour it gets another restart.
func TestRepairRestart(t *testing.T) {
	s := startRepairing(t, "repair-restart", 1, nil)
	name := s.first[0]
	if got := s.repairs(); got != "False Healthy: all VMs are healthy" {
		t.Errorf("condition = %q", got)
	}
	nodeReadyIs(t, name, corev1.ConditionUnknown)
	s.passes(19)
	s.expect("for 9 minutes", 0, 0)
	if s.vm(name).UnhealthySince == nil || !strings.Contains(s.repairs(), "isn't Ready, for less than 10m0s") {
		t.Errorf("VM = %+v, condition = %q", s.vm(name), s.repairs())
	}
	s.passes(4)
	s.expect("for 11 minutes", 1, 0)
	if vm := s.pve.vms[int(s.vm(name).VMID)]; !vm.running {
		t.Error("the VM wasn't started again")
	}
	nodeReadyIs(t, name, corev1.ConditionTrue)
	s.passes(2)
	if e := s.vm(name); e.UnhealthySince != nil || e.RestartedAt == nil || e.Phase != v1alpha1.VMPhaseReady {
		t.Errorf("VM = %+v, want it healthy, and the restart remembered", e)
	}
	s.passes(120)
	if e := s.vm(name); e.RestartedAt != nil {
		t.Errorf("restartedAt = %v an hour later", e.RestartedAt)
	}
	nodeReadyIs(t, name, corev1.ConditionFalse)
	s.passes(23)
	s.expect("again after an hour", 2, 0)
	nodeReadyIs(t, name, corev1.ConditionTrue)
	s.passes(20)
	nodeReadyIs(t, name, corev1.ConditionUnknown)
	s.passes(19)
	s.expect("again after 10 minutes", 2, 0)
	s.passes(8)
	if s.left() != 0 || s.usable() != 1 || !nodeGone(t, name) {
		t.Errorf("%d of the first VMs left, %d usable; want a new one", s.left(), s.usable())
	}
	restarts := testutil.ToFloat64(vmRepairs.WithLabelValues(s.name, "restart"))
	replaced := testutil.ToFloat64(vmRepairs.WithLabelValues(s.name, "replace"))
	if restarts != 2 || replaced != 1 {
		t.Errorf("the metric has %v restarts and %v replacements, want 2 and 1", restarts, replaced)
	}
}

// A restart doesn't help. One VM at a time, also when another replica takes over in between.
func TestRepairReplace(t *testing.T) {
	s := startRepairing(t, "repair-replace", 5, nil)
	nodeReadyIs(t, s.first[1], corev1.ConditionUnknown)
	nodeReadyIs(t, s.first[3], corev1.ConditionUnknown)
	var gone []int
	for i := range 160 {
		s.pass()
		if i%7 == 3 { // the other replica only knows the status
			r := newNodePoolReconciler(s.pve)
			r.Now, r.DrainTimeout, r.ResyncPeriod = s.r.Now, s.r.DrainTimeout, s.r.ResyncPeriod
			s.r = r
		}
		if n := s.n - s.left(); n > len(gone) {
			gone = append(gone, i)
		}
		if s.left() == 3 && s.usable() == 5 {
			break
		}
	}
	if len(gone) != 2 || s.usable() != 5 || s.vm(s.first[1]) != nil || s.vm(s.first[3]) != nil {
		t.Fatalf("gone after passes %v, %d usable, VMs %+v; condition %q", gone, s.usable(), getNodePool(t, s.name).Status.VMs, s.repairs())
	}
	if gone[0] < 39 || gone[1]-gone[0] < 19 {
		t.Errorf("gone after passes %v: want 10 minutes before the restart, 10 after it, and then the same for the second VM's restart", gone)
	}
	if s.most > 6 {
		t.Errorf("%d VMs at the same time, want 5 and the one that is being deleted at most", s.most)
	}
	// 2 restarts, and the shutdown of 2 VMs before they were deleted.
	if got := s.pve.count("Shutdown"); got != 4 {
		t.Errorf("%d shutdowns, want 4", got)
	}
}

// What is left alone.
func TestRepairNot(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*v1alpha1.VMNodePoolSpec)
		sick   int
		change func(s *replacing)
		want   string // in the condition; "" for no condition
	}{
		{name: "off", mutate: func(spec *v1alpha1.VMNodePoolSpec) { spec.Repair = nil }, sick: 1},
		{name: "too-many", sick: 3, want: "3 of 5 VMs are unhealthy, and repair.maxUnhealthy allows 2"},
		{name: "number", mutate: func(spec *v1alpha1.VMNodePoolSpec) { spec.Repair.MaxUnhealthy = "1" }, sick: 2, want: "allows 1"},
		{name: "never", mutate: func(spec *v1alpha1.VMNodePoolSpec) { spec.Repair.MaxUnhealthy = "0" }, sick: 1, want: "allows 0"},
		{name: "longer", mutate: func(spec *v1alpha1.VMNodePoolSpec) { spec.Repair.After = "2h" }, sick: 1, want: "for less than 2h"},
		{name: "cordoned", sick: 1, want: "its node is cordoned", change: func(s *replacing) {
			node := getNode(s.t, s.first[0])
			node.Spec.Unschedulable = true
			update(s.t, node)
		}},
		{name: "protected", sick: 1, want: "protected by " + v1alpha1.DoNotDisruptAnnotation, change: func(s *replacing) {
			node := getNode(s.t, s.first[0])
			node.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"}
			update(s.t, node)
		}},
		{name: "offline", mutate: func(spec *v1alpha1.VMNodePoolSpec) { spec.Repair.MaxUnhealthy = "100%" }, sick: 1, want: "is offline", change: func(s *replacing) {
			at := s.vm(s.first[0]).Node
			for i := range s.pve.nodes {
				if s.pve.nodes[i].Node == at {
					s.pve.nodes[i].Status = "offline"
				}
			}
		}},
		{name: "config", sick: 1, want: "the configuration isn't ready", change: func(s *replacing) {
			np := getNodePool(s.t, s.name)
			np.Spec.CloudInitConfigRef.Name = "repair-none"
			update(s.t, &np)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startRepairing(t, "repair-not-"+tt.name, 5, tt.mutate)
			for _, name := range s.first[:tt.sick] {
				nodeReadyIs(t, name, corev1.ConditionUnknown)
			}
			if tt.change != nil {
				tt.change(s)
			}
			s.passes(80)
			s.expect("after 40 minutes", 0, 0)
			if got := s.repairs(); (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
				t.Errorf("condition = %q, want %q", got, tt.want)
			}
		})
	}
}

// Once fewer are unhealthy, the rest is repaired.
func TestRepairAfterAll(t *testing.T) {
	s := startRepairing(t, "repair-later", 5, nil)
	for _, name := range s.first[:4] {
		nodeReadyIs(t, name, corev1.ConditionUnknown)
	}
	s.passes(60)
	s.expect("with 4 of 5", 0, 0)
	for _, name := range s.first[:3] {
		nodeReadyIs(t, name, corev1.ConditionTrue)
	}
	s.passes(4)
	s.expect("with 1 of 5", 1, 0)
}

// A VM that never came up is replaced without a restart, with ever more time in between.
func TestRepairFailed(t *testing.T) {
	s := startRepairing(t, "repair-failed", 1, nil)
	s.pve.agentDown = true
	np := getNodePool(t, s.name)
	np.Spec.Replicas = ptr(int32(2))
	update(t, &np)
	known := map[string]bool{s.first[0]: true}
	for range 260 { // 130 minutes
		s.pass()
		for _, e := range getNodePool(t, s.name).Status.VMs {
			known[e.Name] = true
		}
	}
	// The first one runs on: its node is Ready. A new one takes 30 minutes to fail and 10 to go.
	if len(known) < 4 || len(known) > 5 || s.left() != 1 {
		t.Errorf("%d VMs in 130 minutes, %d of the first left; want 3 or 4 new ones and the first one", len(known), s.left())
	}
	if got := s.r.backoffs[s.name].delay; got < 4*minBackoff { // doubled each time
		t.Errorf("the pause before the next VM is %s after three or four that failed", got)
	}
	s.pve.agentDown = false
	s.until("up", func() bool { return s.usable() == 2 })
	s.passes(30)
	if got := s.repairs(); got != "False Healthy: all VMs are healthy" {
		t.Errorf("condition = %q", got)
	}
}

// A VM that is off and doesn't start can't be restarted: it is replaced.
func TestRepairOff(t *testing.T) {
	s := startRepairing(t, "repair-off", 1, nil)
	id := int(s.vm(s.first[0]).VMID)
	nodeReadyIs(t, s.first[0], corev1.ConditionUnknown)
	s.pve.startExit = func(vmid int) string {
		s.pve.vms[vmid].running = vmid != id || s.left() == 0
		if s.pve.vms[vmid].running {
			return "OK"
		}
		return "start failed"
	}
	s.pve.vms[id].running = false
	for range 60 {
		s.now = s.now.Add(30 * time.Second)
		_ = reconcileOnce(t, s.r, s.name) // the start fails
		if s.left() == 0 {
			break
		}
	}
	s.expect("a VM that doesn't start", 0, 1)
	s.until("up", func() bool { return s.usable() == 1 })
}

// Proxmox doesn't answer the restart: it is tried again, and then counted once.
func TestRepairBusy(t *testing.T) {
	s := startRepairing(t, "repair-busy", 1, nil)
	nodeReadyIs(t, s.first[0], corev1.ConditionUnknown)
	tries := 0
	s.pve.before = func(call string) {
		s.pve.err = nil
		if !strings.HasPrefix(call, "Shutdown") {
			return
		}
		if tries++; tries < 3 {
			s.pve.err = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		}
	}
	s.passes(24)
	if e := s.vm(s.first[0]); e == nil || e.RestartedAt == nil {
		t.Fatalf("VM = %+v, want it restarted; condition %q", e, s.repairs())
	}
	s.expect("after two attempts without an answer", 3, 0)
}

// nextCheck reconciles once, and returns when the next time is.
func (s *replacing) nextCheck() time.Duration {
	s.t.Helper()
	res, err := s.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: s.name}})
	if err != nil {
		s.t.Fatal(err)
	}
	return res.RequeueAfter
}

// A pool that has nothing else to do still notices a broken VM soon, and not only when its next
// regular check comes.
func TestRepairAndFailoverLookSoon(t *testing.T) {
	for name, tt := range map[string]struct {
		repair, failover string
		want             time.Duration
	}{
		"neither":  {"", "", 5 * time.Minute},
		"default":  {"10m", "", 150 * time.Second},
		"short":    {"1m", "", time.Minute},
		"long":     {"2h", "", 5 * time.Minute},
		"failover": {"", "8m", 2 * time.Minute},
		"both":     {"1h", "6m", 90 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			s := startRepairing(t, "look-soon-"+name, 1, func(spec *v1alpha1.VMNodePoolSpec) {
				spec.Repair = nil
				if tt.repair != "" {
					spec.Repair = &v1alpha1.Repair{After: tt.repair}
				}
				if tt.failover != "" {
					spec.Failover = &v1alpha1.Failover{After: tt.failover}
				}
			})
			s.r.ResyncPeriod = 5 * time.Minute
			s.passes(3)
			if got := s.nextCheck(); got < tt.want*9/10 || got > tt.want*11/10 {
				t.Errorf("the next check is in %s, want about %s", got, tt.want)
			}
		})
	}
}
