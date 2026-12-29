package controller

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// startEmptying is a node pool that keeps its outdated VMs, spread over pve1, pve2 and pve3.
func startEmptying(t *testing.T, name string, n int32, mutate func(*v1alpha1.VMNodePoolSpec)) *replacing {
	t.Helper()
	return startReplacing(t, name, n, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.Disruption.Outdated = v1alpha1.OutdatedKeep
		if mutate != nil {
			mutate(spec)
		}
	})
}

func (s *replacing) empty(nodes string) {
	s.t.Helper()
	np := getNodePool(s.t, s.name)
	if np.Annotations == nil {
		np.Annotations = map[string]string{}
	}
	np.Annotations[v1alpha1.MaintenanceAnnotation] = nodes
	if nodes == "" {
		delete(np.Annotations, v1alpha1.MaintenanceAnnotation)
	}
	update(s.t, &np)
}

// on returns the names of the VMs on a Proxmox node.
func (s *replacing) on(node string) (names []string) {
	for _, e := range getNodePool(s.t, s.name).Status.VMs {
		if e.Node == node {
			names = append(names, e.Name)
		}
	}
	return names
}

func (s *replacing) emptying() string {
	c := meta.FindStatusCondition(getNodePool(s.t, s.name).Status.Conditions, v1alpha1.ConditionEmptying)
	if c == nil {
		return ""
	}
	return string(c.Status) + " " + c.Reason + ": " + c.Message
}

func (s *replacing) emptied() string { return getNodePool(s.t, s.name).Status.EmptiedProxmoxNodes }

// All VMs of one Proxmox node move, one after the other, and none comes back while the
// annotation is there. Budgets don't hold back what somebody asks for.
func TestMaintenance(t *testing.T) {
	s := startEmptying(t, "maint", 6, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0"}}
	})
	old, others := s.on("pve1"), append(s.on("pve2"), s.on("pve3")...)
	if len(old) != 2 || len(others) != 4 {
		t.Fatalf("%d VMs on pve1 and %d on the others, want 2 and 4", len(old), len(others))
	}
	for i, name := range append(old, others...) {
		podOn(t, name, s.name+"-"+string(rune('a'+i)), owned("100m", nil))
	}
	s.empty("pve1")
	s.pass()
	if got := s.emptying(); !strings.HasPrefix(got, "True Emptying: 2 VM(s) left: ") || !strings.Contains(got, old[0]+" on pve1") || s.emptied() != "" {
		t.Errorf("says %q, emptied %q", got, s.emptied())
	}
	s.until("pve1 is empty", func() bool { return s.emptied() != "" })
	if n := len(s.on("pve1")); n != 0 || s.emptied() != "pve1" || s.emptying() != "False Empty: no VM of the pool is on pve1" {
		t.Errorf("%d VMs on pve1, emptied %q, says %q", n, s.emptied(), s.emptying())
	}
	s.passes(10)
	for _, name := range others {
		if !s.has(name) {
			t.Errorf("VM %s is gone, but was on another node", name)
		}
	}
	np := getNodePool(t, s.name)
	if s.most != 7 || s.fewest < 6 || s.usable() != 6 || np.Status.OutdatedVMs != 0 || avoidedNodes(t, s.name) != 0 {
		t.Errorf("at most %d VMs, at least %d usable, now %d, %d outdated, %d avoided", s.most, s.fewest, s.usable(), np.Status.OutdatedVMs, avoidedNodes(t, s.name))
	}

	np.Spec.Replicas = ptr(int32(9))
	update(t, &np)
	s.passes(10)
	if n := len(s.on("pve1")); n != 0 || s.usable() != 9 {
		t.Errorf("%d of %d VMs on pve1 while it is under maintenance", n, s.usable())
	}
	s.empty("")
	s.pass()
	if s.emptied() != "" || s.emptying() != "" {
		t.Errorf("emptied %q, says %q after the maintenance", s.emptied(), s.emptying())
	}
	np = getNodePool(t, s.name)
	np.Spec.Replicas = ptr(int32(10))
	update(t, &np)
	s.passes(6)
	if n := len(s.on("pve1")); n != 1 {
		t.Errorf("%d VMs on pve1 after the maintenance, want the new one", n)
	}
}

// VMs that can't be anywhere else stay, also those with fixed names, which go before their
// successor comes.
func TestMaintenanceNowhereElse(t *testing.T) {
	for name, names := range map[string][]string{"maint-only": nil, "maint-only-fixed": {"maint-only-one", "maint-only-two"}} {
		t.Run(name, func(t *testing.T) {
			s := startEmptying(t, name, 2, func(spec *v1alpha1.VMNodePoolSpec) {
				spec.Placement.Nodes, spec.VMNames = []string{"pve1"}, names
			})
			s.empty("pve1")
			s.passes(20)
			if s.left() != 2 || s.usable() != 2 || s.most != 2 || s.emptied() != "" {
				t.Errorf("%d left, %d usable, at most %d, emptied %q; want both to stay", s.left(), s.usable(), s.most, s.emptied())
			}
			if got := s.emptying(); !strings.HasPrefix(got, "True Emptying: 2 VM(s) left") || !strings.Contains(got, "pve1: it is under maintenance") {
				t.Errorf("says %q, want why", got)
			}
		})
	}
}

// With fixed names, the old VM goes first.
func TestMaintenanceFixedNames(t *testing.T) {
	s := startEmptying(t, "maint-fixed", 3, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.VMNames = []string{"maint-fixed-a", "maint-fixed-b", "maint-fixed-c"}
	})
	s.empty("pve1, pve3")
	s.until("both are empty", func() bool { return s.emptied() != "" && s.usable() == 3 })
	if len(s.on("pve2")) != 3 || s.emptied() != "pve1, pve3" || s.most != 3 || s.left() != 3 {
		t.Errorf("%d VMs on pve2, emptied %q, at most %d, %d of the names", len(s.on("pve2")), s.emptied(), s.most, s.left())
	}
}

// A wrong name must not look like a node that is empty.
func TestMaintenanceWrongName(t *testing.T) {
	s := startEmptying(t, "maint-wrong", 1, nil)
	s.empty("pve1,pve11")
	s.passes(6)
	if got := s.emptying(); !strings.HasPrefix(got, "False NodeNotFound: ") || !strings.Contains(got, ": pve11") || s.emptied() != "" {
		t.Errorf("says %q, emptied %q", got, s.emptied())
	}
}

// A protected node stays, and says so. Without the annotation, everything is as before.
func TestMaintenanceProtected(t *testing.T) {
	s := startEmptying(t, "maint-kept", 3, nil)
	name := s.on("pve1")[0]
	node := s.node(name)
	node.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"}
	update(t, node)
	s.empty("pve1")
	s.passes(10)
	if got := s.emptying(); !s.has(name) || s.emptied() != "" || !strings.Contains(got, "is protected by "+v1alpha1.DoNotDisruptAnnotation) {
		t.Errorf("says %q, emptied %q; want the VM to stay", got, s.emptied())
	}
	s.empty("")
	s.passes(3)
	if s.left() != 3 || s.says() != "" || s.emptying() != "" || avoidedNodes(t, s.name) != 0 || cordonedNodes(t, s.name) != 0 {
		t.Errorf("%d left, says %q and %q, %d avoided, %d cordoned", s.left(), s.says(), s.emptying(), avoidedNodes(t, s.name), cordonedNodes(t, s.name))
	}
}

// The room for pending pods doesn't count nodes under maintenance.
func TestMaintenanceRoom(t *testing.T) {
	np := validVMNodePool("maint-room", "any")
	np.Spec.Placement.MaxVMsPerNode = ptr(int32(2))
	nodes := []proxmox.Resource{{Node: "pve1", Status: "online"}, {Node: "pve2", Status: "online"}}
	if n := freePlaces(np, nodes); n != 4 {
		t.Fatalf("%d places, want 4", n)
	}
	np.Annotations = map[string]string{v1alpha1.MaintenanceAnnotation: "pve2"}
	if n := freePlaces(np, nodes); n != 2 {
		t.Errorf("%d places, want 2", n)
	}
}
