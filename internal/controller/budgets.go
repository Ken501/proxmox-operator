package controller

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// Limits on how many VMs the operator removes by itself at the same time, and when.

// mayRemove returns how many of the node pool's VMs may be on their way out now.
func (p *pass) mayRemove(why v1alpha1.DisruptionReason, vms int) int {
	most := math.MaxInt32
	for i := range p.nodePool.Spec.Disruption.Budgets {
		b := &p.nodePool.Spec.Disruption.Budgets[i]
		if len(b.Reasons) > 0 && !slices.Contains(b.Reasons, why) {
			continue
		}
		holds, err := holdsAt(b, p.now())
		if err != nil {
			return 0 // the Ready condition says what is wrong
		}
		if holds {
			most = min(most, budgetNodes(b.Nodes, vms))
		}
	}
	return most
}

// budgetNodes returns how many of vms a budget's nodes are. Percentages are rounded up.
func budgetNodes(nodes string, vms int) int {
	percent, isPercent := strings.CutSuffix(nodes, "%")
	n, err := strconv.Atoi(percent)
	switch {
	case err != nil:
		return 0
	case isPercent:
		return (n*vms + 99) / 100
	}
	return n
}

// holdsAt reports whether a budget holds at a time: always without a schedule, and otherwise
// from each time of the schedule, for its duration.
func holdsAt(b *v1alpha1.DisruptionBudget, now time.Time) (bool, error) {
	if b.Schedule == "" {
		return true, nil
	}
	if b.TimeZone == "Local" { // the operator's own, which nobody can tell from outside
		return false, fmt.Errorf("unknown time zone %q", b.TimeZone)
	}
	zone, err := time.LoadLocation(b.TimeZone) // UTC when empty
	if err != nil {
		return false, err
	}
	starts, err := cron.ParseStandard(b.Schedule)
	if err != nil {
		return false, fmt.Errorf("schedule %q: %w", b.Schedule, err)
	}
	lasts, err := time.ParseDuration(b.Duration)
	if err != nil {
		return false, fmt.Errorf("duration: %w", err)
	}
	first := starts.Next(now.In(zone).Add(-lasts))
	if first.IsZero() {
		return false, fmt.Errorf("schedule %q: that time never comes", b.Schedule)
	}
	return !first.After(now), nil
}

// validateBudgets returns what is wrong with the budgets that the API server can't check, or "".
func validateBudgets(budgets []v1alpha1.DisruptionBudget) string {
	for i := range budgets {
		if _, err := holdsAt(&budgets[i], time.Now()); err != nil {
			return fmt.Sprintf("disruption.budgets[%d]: %v", i, err)
		}
	}
	return ""
}
