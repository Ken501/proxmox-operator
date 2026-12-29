package controller

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// startFailover is a node pool of n VMs, each with a node, that replaces lost ones.
func startFailover(t *testing.T, name string, n int32, mutate func(*v1alpha1.VMNodePoolSpec)) *replacing {
	t.Helper()
	forgetVMs(t)
	return startReplacing(t, name, n, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.Disruption.Outdated = v1alpha1.OutdatedKeep
		spec.Failover = &v1alpha1.Failover{}
		if mutate != nil {
			mutate(spec)
		}
	})
}

func (s *replacing) nodeStatus(pve, status string) {
	s.pve.mu.Lock()
	defer s.pve.mu.Unlock()
	for i := range s.pve.nodes {
		if s.pve.nodes[i].Node == pve {
			s.pve.nodes[i].Status = status
		}
	}
}

// goDown takes the Proxmox node of the first VM offline, and the Kubernetes nodes of its VMs with it.
func (s *replacing) goDown() (pve string, gone []string) {
	s.t.Helper()
	pve = s.vm(s.first[0]).Node
	s.nodeStatus(pve, "offline")
	for _, e := range getNodePool(s.t, s.name).Status.VMs {
		if e.Node == pve {
			gone = append(gone, e.Name)
			nodeReadyIs(s.t, e.Name, corev1.ConditionUnknown)
		}
	}
	return pve, gone
}

// templateEverywhere puts the template on pve3 too, where the fake has none.
func (s *replacing) templateEverywhere() {
	s.t.Helper()
	s.pve.mu.Lock()
	tpl := *s.pve.vms[9000]
	tpl.vmid, tpl.node = 9002, "pve3"
	s.pve.vms[9002] = &tpl
	s.pve.mu.Unlock()
	if err := reconcileOnce(s.t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: s.pve}, s.name+"-config"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *replacing) condition(kind string) string {
	s.t.Helper()
	c := meta.FindStatusCondition(getNodePool(s.t, s.name).Status.Conditions, kind)
	if c == nil {
		return ""
	}
	return string(c.Status) + " " + c.Reason + ": " + c.Message
}

// leaving are the VMs marked for deletion.
func (s *replacing) leaving() (n int) {
	for _, e := range getNodePool(s.t, s.name).Status.VMs {
		if e.Phase == v1alpha1.VMPhaseDeleting {
			n++
		}
	}
	return n
}

// The VMs of an offline node are replaced on others, also when another replica takes over. The old ones
// go when their node is back, and the pool has the VMs it should have all along.
func TestFailover(t *testing.T) {
	s := startFailover(t, "failover", 5, nil)
	if got := s.condition(v1alpha1.ConditionFailover); !strings.HasPrefix(got, "False Healthy") {
		t.Errorf("condition = %q", got)
	}
	pve, gone := s.goDown()
	s.passes(19)
	if s.leaving() != 0 || len(getNodePool(t, s.name).Status.VMs) != 5 || !strings.Contains(s.condition(v1alpha1.ConditionFailover), "lost for less than 10m0s") {
		t.Fatalf("after 9 minutes: %d leaving, condition %q", s.leaving(), s.condition(v1alpha1.ConditionFailover))
	}
	r := newNodePoolReconciler(s.pve)
	r.Now, r.DrainTimeout, r.ResyncPeriod = s.r.Now, s.r.DrainTimeout, s.r.ResyncPeriod
	s.r = r
	s.passes(12)
	np := getNodePool(t, s.name)
	if s.leaving() != len(gone) || len(np.Status.VMs) != 5+len(gone) || np.Status.Replicas != 5 {
		t.Fatalf("%d leaving, %d VMs, want %d and %d; condition %q", s.leaving(), len(np.Status.VMs), len(gone), 5+len(gone), s.condition(v1alpha1.ConditionFailover))
	}
	for _, e := range np.Status.VMs {
		if e.Phase == v1alpha1.VMPhaseReady && e.Node == pve || e.Phase == v1alpha1.VMPhaseDeleting && e.Node != pve {
			t.Errorf("VM %s is %s on %s", e.Name, e.Phase, e.Node)
		}
	}
	if got := s.condition(v1alpha1.ConditionReady); !strings.HasPrefix(got, "True Ready: 5/5 VMs ready, and ") {
		t.Errorf("condition = %q", got)
	}
	if got := s.condition(v1alpha1.ConditionFailover); !strings.HasPrefix(got, "True FailedOver") || !strings.Contains(got, pve) {
		t.Errorf("condition = %q", got)
	}
	s.passes(60) // nothing more happens, however long it takes
	if np := getNodePool(t, s.name); len(np.Status.VMs) != 5+len(gone) {
		t.Fatalf("%d VMs, want %d", len(np.Status.VMs), 5+len(gone))
	}

	s.nodeStatus(pve, "online")
	s.passes(12)
	np = getNodePool(t, s.name)
	if len(np.Status.VMs) != 5 || s.usable() != 5 || s.left() != 5-len(gone) {
		t.Errorf("%d VMs, %d usable, %d of the first; want 5, 5 and %d", len(np.Status.VMs), s.usable(), s.left(), 5-len(gone))
	}
	for _, name := range gone {
		if s.vm(name) != nil || !nodeGone(t, name) {
			t.Errorf("%s or its node is still there", name)
		}
	}
	if got := s.condition(v1alpha1.ConditionFailover); !strings.HasPrefix(got, "False Healthy") {
		t.Errorf("condition = %q", got)
	}
}

// What only looks like a lost VM is left alone.
func TestFailoverWaits(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*v1alpha1.VMNodePoolSpec)
		change func(s *replacing, pve string, gone []string)
		want   string
	}{
		{name: "running", want: "so it still runs", change: func(s *replacing, _ string, gone []string) {
			for _, name := range gone { // Proxmox lost the network between its nodes, the VMs didn't
				nodeReadyIs(s.t, name, corev1.ConditionTrue)
			}
		}},
		{name: "ha", want: "Proxmox HA takes care of it", change: func(s *replacing, _ string, _ []string) {
			s.pve.mu.Lock()
			defer s.pve.mu.Unlock()
			for _, vm := range s.pve.vms {
				vm.haState = "started"
			}
		}},
		{name: "network", want: "2 Proxmox nodes are offline", change: func(s *replacing, pve string, _ []string) {
			for _, e := range getNodePool(s.t, s.name).Status.VMs {
				if e.Node != pve {
					s.nodeStatus(e.Node, "offline")
					nodeReadyIs(s.t, e.Name, corev1.ConditionUnknown)
					return
				}
			}
		}},
		{name: "hangs", want: "no Proxmox node with VMs of the pool is offline", change: func(s *replacing, pve string, _ []string) {
			s.nodeStatus(pve, "online")
			s.pve.hangs = pve
		}},
		{name: "off", mutate: func(spec *v1alpha1.VMNodePoolSpec) { spec.Failover = nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startFailover(t, "failover-not-"+tt.name, 5, tt.mutate)
			pve, gone := s.goDown()
			if tt.change != nil {
				tt.change(s, pve, gone)
			}
			s.passes(60)
			if np := getNodePool(t, s.name); s.leaving() != 0 || len(np.Status.VMs) != 5 || s.left() != 5 {
				t.Errorf("%d leaving, %d VMs, %d of the first; want 0, 5 and 5", s.leaving(), len(np.Status.VMs), s.left())
			}
			if got := s.condition(v1alpha1.ConditionFailover); (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
				t.Errorf("condition = %q, want %q", got, tt.want)
			}
		})
	}
}

// A lost VM stays while no other can take its place, since it may come back with its node.
func TestFailoverImpossible(t *testing.T) {
	for _, tt := range []struct {
		name           string
		block, unblock func(s *replacing)
		givenUp        int
		want           string
	}{
		{name: "template", want: "no Proxmox node with a template is online",
			unblock: func(s *replacing) { s.templateEverywhere() }},
		{name: "clone", want: "the VM before is still to be created", givenUp: 1, // not all of them for nothing
			block:   func(s *replacing) { s.templateEverywhere(); s.pve.cloneErr = errors.New("disk full") },
			unblock: func(s *replacing) { s.pve.cloneErr = nil }},
		{name: "limit", want: "limits.cores 1 reached",
			block: func(s *replacing) {
				s.templateEverywhere()
				s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.Limits = &v1alpha1.Limits{Cores: ptr(int32(1))} })
			},
			unblock: func(s *replacing) { s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.Limits = nil }) }},
		{name: "config", want: "the configuration isn't ready",
			block: func(s *replacing) {
				s.templateEverywhere()
				s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.CloudInitConfigRef.Name = "failover-none" })
			},
			unblock: func(s *replacing) {
				s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.CloudInitConfigRef.Name = s.name + "-config" })
			}},
		{name: "pool", want: "the configuration isn't ready",
			block: func(s *replacing) {
				s.templateEverywhere()
				s.edit(func(spec *v1alpha1.VMNodePoolSpec) {
					spec.Placement.Weights = map[string]v1alpha1.NodeWeight{"pve9": 50}
				})
			},
			unblock: func(s *replacing) { s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.Placement.Weights = nil }) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := startFailover(t, "failover-cant-"+tt.name, 4, func(spec *v1alpha1.VMNodePoolSpec) { spec.Failover.MaxNodes = 2 })
			if tt.block != nil {
				tt.block(s)
			}
			s.nodeStatus("pve1", "offline") // these two have the template
			s.nodeStatus("pve2", "offline")
			var gone []string
			for _, e := range getNodePool(t, s.name).Status.VMs {
				if e.Node != "pve3" {
					gone = append(gone, e.Name)
					nodeReadyIs(t, e.Name, corev1.ConditionUnknown)
				}
			}
			if len(gone) < 2 {
				t.Fatalf("only %v lost", gone)
			}
			s.passes(50)
			if got := s.condition(v1alpha1.ConditionFailover); s.leaving() != tt.givenUp || !strings.HasPrefix(got, "False Waiting") || !strings.Contains(got, tt.want) {
				t.Fatalf("%d leaving, condition %q, want %q", s.leaving(), got, tt.want)
			}
			tt.unblock(s)
			s.passes(60)
			if s.leaving() != len(gone) || s.usable() != 4 {
				t.Errorf("%d leaving of %d lost, %d usable; condition %q", s.leaving(), len(gone), s.usable(), s.condition(v1alpha1.ConditionFailover))
			}
		})
	}
}

// Without the setting again, the condition and the times go.
func TestFailoverTurnedOff(t *testing.T) {
	s := startFailover(t, "failover-off-again", 2, nil)
	_, gone := s.goDown()
	s.passes(4)
	s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.Failover = nil })
	s.passes(60)
	if got := s.condition(v1alpha1.ConditionFailover); got != "" || s.vm(gone[0]).LostSince != nil || s.leaving() != 0 {
		t.Errorf("condition = %q, VM = %+v, %d leaving", got, s.vm(gone[0]), s.leaving())
	}
}

// A node that comes back in time keeps its VMs, and the time starts again when it goes once more.
func TestFailoverInTime(t *testing.T) {
	s := startFailover(t, "failover-back", 3, nil)
	pve, gone := s.goDown()
	s.passes(16)
	s.nodeStatus(pve, "online")
	for _, name := range gone {
		nodeReadyIs(t, name, corev1.ConditionTrue)
	}
	s.passes(2)
	if e := s.vm(gone[0]); e.LostSince != nil {
		t.Errorf("lostSince = %v", e.LostSince)
	}
	s.goDown()
	s.passes(16)
	if s.leaving() != 0 {
		t.Errorf("%d VMs replaced after 8 minutes", s.leaving())
	}
	s.passes(8)
	if s.leaving() != len(gone) {
		t.Errorf("%d VMs replaced after 12 minutes, want %d", s.leaving(), len(gone))
	}
}

// maxNodes allows more, and VMs that wait for their node hold up neither repairs nor updates.
func TestFailoverHoldsNothingUp(t *testing.T) {
	s := startFailover(t, "failover-more", 4, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.Failover.MaxNodes, spec.Failover.After = 2, "2m"
		spec.Repair = &v1alpha1.Repair{After: "2m"}
		spec.Disruption.Outdated = v1alpha1.OutdatedReplace
	})
	var other string
	s.templateEverywhere()
	pve, _ := s.goDown()
	for _, e := range getNodePool(t, s.name).Status.VMs {
		if e.Node != pve && (other == "" || e.Node == other) {
			other = e.Node
			s.nodeStatus(other, "offline")
			nodeReadyIs(t, e.Name, corev1.ConditionUnknown)
		}
	}
	s.passes(16)
	waiting := s.leaving()
	if waiting < 2 || s.usable() != 4 {
		t.Fatalf("%d leaving, %d usable; condition %q", waiting, s.usable(), s.condition(v1alpha1.ConditionFailover))
	}
	var sick string
	for _, e := range getNodePool(t, s.name).Status.VMs {
		if e.Phase == v1alpha1.VMPhaseReady {
			sick = e.Name
		}
	}
	before := s.pve.count("Shutdown")
	nodeReadyIs(t, sick, corev1.ConditionUnknown)
	s.passes(8)
	if got := s.pve.count("Shutdown") - before; got != 1 {
		t.Errorf("%d restarts of an unhealthy VM, want 1; condition %q", got, s.repairs())
	}
	nodeReadyIs(t, sick, corev1.ConditionTrue)
	s.passes(2)
	s.change()
	s.until("updated", func() bool {
		np := getNodePool(t, s.name)
		return np.Status.OutdatedVMs == 0 && np.Status.ExtraVMs == 0 && s.usable() == 4 && len(np.Status.VMs) == 4+waiting
	})
}

// A lost VM keeps its name from vmNames until its node is back. When it is outdated too, the pool
// doesn't wait for the name, but makes the new VM with a generated one.
func TestFailoverFixedNames(t *testing.T) {
	s := startFailover(t, "failover-names", 2, func(spec *v1alpha1.VMNodePoolSpec) {
		spec.VMNames = []string{"failover-name-a", "failover-name-b"}
		spec.Disruption.Outdated = v1alpha1.OutdatedReplace
		spec.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0"}} // only the failover does something
	})
	s.templateEverywhere()
	s.change()
	s.passes(2)
	if n := getNodePool(t, s.name).Status.OutdatedVMs; n != 2 {
		t.Fatalf("%d outdated VMs, want 2", n)
	}
	_, gone := s.goDown()
	s.passes(60)
	if s.leaving() != len(gone) || s.usable() != 2 {
		t.Errorf("%d leaving of %d lost, %d usable; conditions %q and %q", s.leaving(), len(gone), s.usable(),
			s.condition(v1alpha1.ConditionFailover), s.condition(v1alpha1.ConditionReady))
	}
}
