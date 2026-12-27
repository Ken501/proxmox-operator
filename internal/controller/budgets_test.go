package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func TestBudgetHolds(t *testing.T) {
	work := v1alpha1.DisruptionBudget{Nodes: "0", Schedule: "0 8 * * mon-fri", Duration: "10h"}
	madrid, night, dst := work, work, work
	madrid.TimeZone = "Europe/Madrid"
	night.Schedule, night.Duration = "0 22 * * *", "8h"
	dst.TimeZone, dst.Schedule, dst.Duration = "Europe/Madrid", "30 2 * * *", "1h" // 2:30 doesn't exist on 2026-03-29
	for _, tt := range []struct {
		name   string
		budget v1alpha1.DisruptionBudget
		at     string
		want   bool
	}{
		{"always", v1alpha1.DisruptionBudget{Nodes: "1"}, "2026-12-26T03:00:00Z", true},
		{"just before", work, "2026-12-28T07:59:59Z", false},
		{"at the start", work, "2026-12-28T08:00:00Z", true},
		{"in the middle", work, "2026-12-28T12:00:00Z", true},
		{"last second", work, "2026-12-28T17:59:59Z", true},
		{"at the end", work, "2026-12-28T18:00:00Z", false},
		{"weekend", work, "2026-12-27T12:00:00Z", false},
		{"winter time", madrid, "2026-12-28T07:30:00Z", true},
		{"summer time", madrid, "2026-07-01T06:30:00Z", true},
		{"before it in summer", madrid, "2026-07-01T05:30:00Z", false},
		{"past midnight", night, "2026-12-28T05:00:00Z", true},
		{"after the night", night, "2026-12-28T06:00:00Z", false},
		{"day after a skipped hour", dst, "2026-03-30T00:45:00Z", true},
	} {
		at, err := time.Parse(time.RFC3339, tt.at)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := holdsAt(&tt.budget, at); err != nil || got != tt.want {
			t.Errorf("%s: holds = %v, %v; want %v", tt.name, got, err, tt.want)
		}
	}
	for nodes, want := range map[string]int{"0": 0, "3": 3, "0%": 0, "10%": 1, "50%": 3, "100%": 5} {
		if got := budgetNodes(nodes, 5); got != want {
			t.Errorf("%s of 5 VMs = %d, want %d", nodes, got, want)
		}
	}
}

func TestBudgetsInvalid(t *testing.T) {
	for name, b := range map[string]v1alpha1.DisruptionBudget{
		"zone":     {Nodes: "1", Schedule: "@daily", Duration: "1h", TimeZone: "Europe/Nowhere"},
		"local":    {Nodes: "1", Schedule: "@daily", Duration: "1h", TimeZone: "Local"},
		"schedule": {Nodes: "1", Schedule: "0 25 * * *", Duration: "1h"},
		"never":    {Nodes: "1", Schedule: "0 0 31 2 *", Duration: "1h"},
	} {
		if msg := validateBudgets([]v1alpha1.DisruptionBudget{{Nodes: "1"}, b}); !strings.HasPrefix(msg, "disruption.budgets[1]: ") {
			t.Errorf("%s: %q", name, msg)
		}
	}
	// What the API server refuses.
	for name, b := range map[string]v1alpha1.DisruptionBudget{
		"nodes":        {Nodes: "-1"},
		"percent":      {Nodes: "101%"},
		"no-duration":  {Nodes: "1", Schedule: "@daily"},
		"no-schedule":  {Nodes: "1", Duration: "1h"},
		"only-zone":    {Nodes: "1", TimeZone: "Europe/Madrid"},
		"seconds":      {Nodes: "1", Schedule: "@daily", Duration: "30s"},
		"zone-in-cron": {Nodes: "1", Schedule: "TZ=Europe/Madrid 0 8 * * *", Duration: "1h"},
		"every":        {Nodes: "1", Schedule: "@every 1h", Duration: "1h"},
		"reason":       {Nodes: "1", Reasons: []v1alpha1.DisruptionReason{"Because"}},
	} {
		np := validVMNodePool("budget-"+name, "none")
		np.Spec.Disruption.Budgets = []v1alpha1.DisruptionBudget{b}
		if err := k8sClient.Create(context.Background(), np); err == nil {
			t.Errorf("%s: accepted", name)
			_ = k8sClient.Delete(context.Background(), np)
		}
	}
}

// goingNow counts the VMs on their way out.
func goingNow(t *testing.T, name string) int {
	t.Helper()
	np, n := getNodePool(t, name), 0
	for i, e := range np.Status.VMs {
		if e.Phase == v1alpha1.VMPhaseDeleting || nodeOf(t, name, i).Spec.Unschedulable {
			n++
		}
	}
	return n
}

func TestBudgetsLimitEmptyNodes(t *testing.T) {
	const name = "budget-one"
	_, _, pass := emptySetup(t, name, 0, 3, func(s *v1alpha1.VMNodePoolSpec) {
		s.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "50%"}, {Nodes: "1", Reasons: []v1alpha1.DisruptionReason{v1alpha1.DisruptionEmpty}}}
	})
	pass(time.Minute)
	pass(6 * time.Minute)
	if n := goingNow(t, name); n != 1 {
		t.Fatalf("%d nodes are going, want 1", n)
	}
	if _, c := scaling(t, name); !strings.Contains(c.Message, "budgets keep 2 empty node(s)") {
		t.Errorf("condition = %q", c.Message)
	}
	for range 60 {
		pass(removingPause + time.Second)
		if len(getNodePool(t, name).Status.VMs) == 0 {
			return
		}
	}
	t.Errorf("%d VMs left, want none in the end", len(getNodePool(t, name).Status.VMs))
}

func TestBudgetWindow(t *testing.T) {
	const name = "budget-window"
	_, r, pass := emptySetup(t, name, 0, 2, nil)
	pass(time.Minute)
	pass(6 * time.Minute)
	if n := goingNow(t, name); n != 2 {
		t.Fatalf("%d nodes are cordoned, want both", n)
	}
	// A window starts just before they go: both are used again.
	start := r.Now().UTC().Add(-time.Minute)
	np := getNodePool(t, name)
	np.Spec.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0", Schedule: start.Format("4 15 * * *"), Duration: "1h"}}
	update(t, &np)
	for range 20 {
		pass(removingPause + time.Second)
	}
	if n, going := vmsLeft(t, name), goingNow(t, name); n != 2 || going != 0 {
		t.Fatalf("%d VMs, %d going during the window; want 2 and none", n, going)
	}
	// When it is over, they go.
	pass(time.Hour)
	pass(time.Minute)
	pass(time.Minute)
	if n := vmsLeft(t, name); n != 0 {
		t.Errorf("%d VMs left after the window", n)
	}
}
