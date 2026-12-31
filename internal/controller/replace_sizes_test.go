package controller

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// A small VM and a large one are replaced, and one of them runs no pods, from the start or once the
// new VM is on its way. The new VM has the size of the one whose pods move, and nothing gets stuck.
func TestReplaceSizes(t *testing.T) {
	for name, tt := range map[string]struct {
		small, later bool // the small VM has a pod; it goes when the new VM comes
		want         string
	}{
		"empty":       {false, false, "8"},
		"both":        {true, false, "8 2"},
		"empty-later": {true, true, "8"},
	} {
		t.Run(name, func(t *testing.T) {
			pool := "replace-sizes-" + name
			pve, r := demandSetup(t, pool, func(s *v1alpha1.VMNodePoolSpec) {
				severalSizes(s)
				s.Disruption.Outdated, s.Disruption.ConsolidateAfter = v1alpha1.OutdatedReplace, "10m"
			})
			r.DrainTimeout = DefaultDrainTimeout
			now := time.Now()
			r.Now = func() time.Time { return now }
			// place puts a pod on a VM that has the cores for it.
			place := func(app, cpu string, cores int32) {
				t.Helper()
				for _, e := range getNodePool(t, pool).Status.VMs {
					if e.Cores == cores && e.Phase == v1alpha1.VMPhaseReady && !nodeGone(t, e.Name) && !isCordoned(t, e.Name) {
						podOn(t, e.Name, pool+"-"+app+"-"+now.Format("150405"), owned(cpu, nil))
						return
					}
				}
				t.Fatalf("no VM with %d cores for pod %s: %+v", cores, app, getNodePool(t, pool).Status.VMs)
			}
			pass := func() {
				t.Helper()
				now = now.Add(30 * time.Second)
				mustReconcile(t, r, pool)
				np := getNodePool(t, pool)
				for i, e := range np.Status.VMs {
					if e.Phase == v1alpha1.VMPhaseReady && nodeGone(t, e.Name) {
						joinNode(t, &np, e, 0)
						node := nodeOf(t, pool, i)
						node.Status.Conditions[0].LastTransitionTime = metav1.NewTime(now)
						if err := k8sClient.Status().Update(context.Background(), node); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
			for _, need := range []struct {
				cpu   string
				cores int32
			}{{"1500m", 2}, {"6", 8}} { // the small VM is the oldest
				waits := pending(t, pool+"-first-"+need.cpu, 1, need.cpu, time.Hour)
				for range 6 {
					pass()
				}
				removeNow(t, waits...)
				if tt.small || need.cores == 8 {
					place(map[int32]string{2: "small", 8: "large"}[need.cores], need.cpu, need.cores)
				}
				now = now.Add(time.Minute)
			}
			first := getNodePool(t, pool)
			if got := coresOf(t, pve, pool); got != "8 2" {
				t.Fatalf("cores = %q", got)
			}
			np := getNodePool(t, pool)
			np.Spec.VM.CPUType = "x86-64-v3"
			update(t, &np)

			gone := false
			for i := 0; ; i++ {
				pass()
				vms := getNodePool(t, pool).Status.VMs
				if tt.later && !gone && len(vms) > 2 {
					gone = true
					var pods corev1.PodList
					if err := k8sClient.List(context.Background(), &pods); err != nil {
						t.Fatal(err)
					}
					for i := range pods.Items {
						if e := slices.IndexFunc(first.Status.VMs, func(e v1alpha1.VMStatus) bool { return e.Name == pods.Items[i].Spec.NodeName }); e >= 0 && first.Status.VMs[e].Cores == 2 {
							removeNow(t, &pods.Items[i])
						}
					}
				}
				for range stopPods(t, pool+"-small-") {
					place("small", "1500m", 2)
				}
				for range stopPods(t, pool+"-large-") {
					place("large", "6", 8)
				}
				old := slices.ContainsFunc(vms, func(e v1alpha1.VMStatus) bool { return has(first.Status.VMs, e.Name) })
				moving := slices.ContainsFunc(vms, func(e v1alpha1.VMStatus) bool { return e.Phase != v1alpha1.VMPhaseReady })
				if !old && !moving && coresOf(t, pve, pool) == tt.want {
					break
				}
				if i > 160 {
					np := getNodePool(t, pool)
					c := condition(t, np.Status.Conditions, v1alpha1.ConditionReplacing)
					t.Fatalf("after 80 minutes, want %q and no old VM: %s; VMs = %+v", tt.want, c.Message, np.Status.VMs)
				}
			}
		})
	}
}
