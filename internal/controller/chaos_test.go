package controller

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// TestChaos does random things to a node pool and its Proxmox, and then leaves them alone. The pool
// must never have too many VMs or touch those of others, and end up as its spec says, with nothing
// left behind. CHAOS_SEEDS=from-to runs other seeds than the few of every run.
func TestChaos(t *testing.T) {
	from, to := 1, 8
	if s := os.Getenv("CHAOS_SEEDS"); s != "" {
		if _, err := fmt.Sscanf(s, "%d-%d", &from, &to); err != nil {
			t.Fatal(err)
		}
	}
	for seed := from; seed <= to; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) { chaos(t, uint64(seed)) })
	}
}

func chaos(t *testing.T, seed uint64) {
	const most = 4
	name := fmt.Sprintf("chaos-%d", seed)
	rnd := rand.New(rand.NewPCG(seed, 1))
	pve := newFakeProxmox()
	now := time.Now()
	restart := func() *VMNodePoolReconciler {
		r := newNodePoolReconciler(pve)
		r.Now, r.DrainTimeout = func() time.Time { return now }, 10*time.Minute
		return r
	}
	r := restart()
	np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	np.Spec.Replicas = ptr(int32(2))
	np.Spec.Disruption = v1alpha1.Disruption{Outdated: v1alpha1.OutdatedReplace}
	create(t, np)

	var did []string
	note := func(format string, args ...any) {
		did = append(did, now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
	}
	fatal := func(format string, args ...any) {
		t.Helper()
		var conds []string
		for _, c := range getNodePool(t, name).Status.Conditions {
			conds = append(conds, fmt.Sprintf("%s %s: %s", c.Type, c.Status, c.Message))
		}
		t.Fatalf("%s\nconditions: %s\nbefore that:\n%s", fmt.Sprintf(format, args...), strings.Join(conds, "; "), strings.Join(did, "\n"))
	}
	ours := func() (vms []*fakeVM) {
		for id, v := range pve.vms {
			if !v.template && id != 100 {
				vms = append(vms, v)
			}
		}
		slices.SortFunc(vms, func(a, b *fakeVM) int { return a.vmid - b.vmid })
		return vms
	}
	locked := func(f func()) {
		pve.mu.Lock()
		defer pve.mu.Unlock()
		f()
	}
	// orphans are ISOs without a VM. The operator can't know of those that it forgot in a restart or
	// with the status.
	forgiven := map[string]bool{}
	orphans := func() (isos []string) {
		locked(func() {
			for id := range pve.isos {
				if !forgiven[id] && !slices.ContainsFunc(ours(), func(v *fakeVM) bool { return strings.HasSuffix(id, "/"+isoFile(v.cfg["name"])) }) {
					isos = append(isos, id)
				}
			}
		})
		return isos
	}
	forgive := func() {
		for _, id := range orphans() {
			forgiven[id] = true
		}
	}
	one := func(f func(*fakeVM)) {
		locked(func() {
			if vms := ours(); len(vms) > 0 {
				if v := vms[rnd.IntN(len(vms))]; v.cfg["lock"] == "" {
					f(v)
				}
			}
		})
	}
	change := func(f func(*v1alpha1.VMNodePool)) {
		got := getNodePool(t, name)
		f(&got)
		if err := k8sClient.Update(context.Background(), &got); err != nil {
			fatal("update: %v", err)
		}
	}
	trouble := 0 // the share of calls that fail, in percent
	pve.before = func(call string) {
		if !strings.HasPrefix(call, "Resources") && !strings.HasPrefix(call, "VMConfig") && !strings.HasPrefix(call, "Guest") && !strings.HasPrefix(call, "Storages") {
			note("%.90s", call)
		}
		pve.err, pve.updateErr = nil, nil
		if rnd.IntN(100) >= trouble {
			return
		}
		switch rnd.IntN(3) {
		case 0:
			pve.err = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		case 1:
			pve.err = errors.New("something went wrong")
		default:
			pve.updateErr = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		}
		if pve.err != nil {
			note("%s fails", call)
		}
	}
	badStarts := false
	pve.startExit = func(vmid int) string {
		if badStarts && rnd.IntN(2) == 0 {
			pve.vms[vmid].running = false
			note("start %d fails", vmid)
			return "start failed: QEMU exited with code 1"
		}
		return "OK"
	}
	cores, gone := int32(2), false
	// forgotten is how many VMs the operator may not find again, because they are still being cloned or
	// their node is offline.
	forgotten := 0
	pass := func() {
		err := reconcileOnce(t, r, name)
		if err != nil {
			note("pass: %v", err)
		}
		now = now.Add(time.Duration(5+rnd.IntN(56)) * time.Second)
		if n := len(ours()); n > most+2+forgotten {
			fatal("%d VMs", n)
		}
		names := map[string]bool{}
		if gone {
			return
		}
		for _, e := range getNodePool(t, name).Status.VMs {
			if names[e.Name] {
				fatal("two VMs are called %s", e.Name)
			}
			names[e.Name] = true
		}
		locked(func() {
			if pve.vms[100] == nil || pve.vms[9000] == nil || pve.vms[9001] == nil {
				fatal("a VM of others is gone")
			}
		})
	}

	for range 60 {
		switch rnd.IntN(16) {
		case 0:
			n := int32(rnd.IntN(most + 1))
			note("scale to %d", n)
			change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = &n })
		case 1:
			trouble = []int{0, 5, 30, 100}[rnd.IntN(4)]
			note("%d %% of the calls fail", trouble)
		case 2:
			note("the operator restarts")
			r = restart()
			forgive()
		case 3:
			known := getNodePool(t, name).Status.VMs
			one(func(v *fakeVM) {
				note("VM %d is deleted by hand", v.vmid)
				delete(pve.vms, v.vmid)
				if !has(known, v.cfg["name"]) {
					forgiven[v.node+"/local:iso/"+isoFile(v.cfg["name"])] = true
				}
			})
		case 4:
			one(func(v *fakeVM) { note("VM %d stops", v.vmid); v.running = false })
		case 5:
			badStarts = !badStarts
			note("bad starts: %v", badStarts)
		case 6:
			cores++
			note("%d cores", cores)
			change(func(np *v1alpha1.VMNodePool) { np.Spec.VM.Cores = cores })
		case 7:
			note("the status is lost")
			got := getNodePool(t, name)
			got.Status.VMs = nil
			forgotten = len(ours())
			if err := k8sClient.Status().Update(context.Background(), &got); err != nil {
				fatal("status: %v", err)
			}
			forgive()
		case 8:
			node := &pve.nodes[rnd.IntN(len(pve.nodes))]
			locked(func() {
				node.Status = map[bool]string{true: "offline", false: "online"}[node.Status == "online"]
				note("%s is %s", node.Node, node.Status)
			})
		case 9:
			pve.slow = !pve.slow
			note("slow tasks: %v", pve.slow)
		case 10:
			note("tasks end with an error")
			pve.completeTasks("something went wrong")
		case 11:
			pve.agentDown = !pve.agentDown
			note("guest agents are down: %v", pve.agentDown)
		case 12:
			if vms := getNodePool(t, name).Status.VMs; len(vms) > 0 {
				which := vms[rnd.IntN(len(vms))].Name
				note("replace %s", which)
				change(func(np *v1alpha1.VMNodePool) {
					np.Annotations = map[string]string{"pvekit.dev/replace": which}
				})
			}
		}
		if rnd.IntN(3) > 0 {
			pve.completeClones()
		}
		if rnd.IntN(3) > 0 {
			pve.completeTasks("OK")
		}
		pass()
	}

	// Everything works again.
	trouble, badStarts, pve.slow, pve.agentDown = 0, false, false, false
	locked(func() {
		for i := range pve.nodes {
			pve.nodes[i].Status = "online"
		}
	})
	note("calm")
	for range 30 { // finds them all
		pve.completeClones()
		pve.completeTasks("OK")
		pass()
	}
	forgotten = 0
	settle := func(want int) {
		for range 240 {
			pve.completeClones()
			pve.completeTasks("OK")
			pass()
		}
		st := getNodePool(t, name).Status
		vms := ours()
		if len(st.VMs) != want || len(vms) != want {
			fatal("%d VMs in the status and %d in Proxmox, want %d", len(st.VMs), len(vms), want)
		}
		for i, v := range vms {
			e := st.VMs[slices.IndexFunc(st.VMs, func(e v1alpha1.VMStatus) bool { return int(e.VMID) == v.vmid })]
			if e.Phase != v1alpha1.VMPhaseReady || len(e.Outdated) > 0 || !v.running || v.cfg["cores"] != fmt.Sprint(cores) || v.cfg["name"] != e.Name {
				fatal("VM %d is %+v, with %v", i, e, v.cfg)
			}
		}
		if left := orphans(); len(left) > 0 {
			fatal("ISOs without a VM: %v", left)
		}
	}
	settle(int(*getNodePool(t, name).Spec.Replicas))
	change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = ptr(int32(0)) })
	settle(0)

	// The next sequence is faster without it.
	if err := k8sClient.Delete(context.Background(), ptr(getNodePool(t, name))); err != nil {
		t.Fatal(err)
	}
	gone = true
	pass()
}
