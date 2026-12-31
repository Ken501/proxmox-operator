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
	chaosSeeds(t, 8, func(t *testing.T, seed uint64) { chaos(t, seed, false) })
}

// TestChaosScaling does the same to a node pool that scales with the pods. In the end every pod must
// run and no VM be left without one.
func TestChaosScaling(t *testing.T) {
	chaosSeeds(t, 2, func(t *testing.T, seed uint64) { chaos(t, seed, true) })
}

func chaosSeeds(t *testing.T, to int, run func(*testing.T, uint64)) {
	from := 1
	if s := os.Getenv("CHAOS_SEEDS"); s != "" {
		if _, err := fmt.Sscanf(s, "%d-%d", &from, &to); err != nil {
			t.Fatal(err)
		}
	}
	for seed := from; seed <= to; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) { run(t, uint64(seed)) })
	}
}

func chaos(t *testing.T, seed uint64, scaling bool) {
	const most = 4
	name := fmt.Sprintf("chaos-%d", seed)
	if scaling {
		name = fmt.Sprintf("chaospods-%d", seed)
	}
	rnd := rand.New(rand.NewPCG(seed, 1))
	pve := newFakeProxmox()
	now := time.Now()
	var did []string
	note := func(format string, args ...any) {
		did = append(did, now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
	}
	apiTrouble := 0 // the share of calls to the API server that fail, in percent
	flaky := flakyClient{k8sClient, func(what string, obj any) (error, error) {
		if rnd.IntN(100) >= apiTrouble {
			return nil, nil
		}
		err := fmt.Errorf("no answer to %s %T", what, obj)
		if rnd.IntN(2) == 0 {
			note("%v", err)
			return err, nil
		}
		note("%v, but it's done", err)
		return nil, err
	}}
	restart := func() *VMNodePoolReconciler {
		r := newNodePoolReconciler(pve)
		r.Client, r.Reader = flaky, flaky
		r.Now, r.DrainTimeout, r.ScaleForPods = func() time.Time { return now }, 10*time.Minute, scaling
		return r
	}
	r := restart()
	if scaling {
		scalingPool(t, pve, name, func(s *v1alpha1.VMNodePoolSpec) {
			s.Replicas = ptr(int32(0))
			s.Disruption = v1alpha1.Disruption{Outdated: v1alpha1.OutdatedReplace, ConsolidateAfter: "2m"}
			if seed%2 == 0 {
				s.Disruption.ConsolidationPolicy = v1alpha1.WhenEmptyOrUnderutilized
			}
		})
	} else {
		np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
		np.Spec.Replicas = ptr(int32(2))
		np.Spec.Disruption = v1alpha1.Disruption{Outdated: v1alpha1.OutdatedReplace}
		create(t, np)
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
	pods := &chaosPods{t: t, pool: name, now: func() time.Time { return now }, cpu: map[string]string{}, note: note, cordoned: map[string]bool{}, running: func(vm string) (up bool) {
		locked(func() {
			up = slices.ContainsFunc(ours(), func(v *fakeVM) bool {
				return v.running && v.cfg["name"] == vm && slices.ContainsFunc(pve.nodes, func(n proxmox.Resource) bool { return n.Node == v.node && n.Status == "online" })
			})
		})
		return up
	}}
	// otherPod adds or removes a pod. There are few enough for one VM each and one that is replaced.
	otherPod := func() {
		app := fmt.Sprintf("%s-%d", name, rnd.IntN(most-1))
		if pods.cpu[app] != "" {
			note("pod %s goes", app)
			pods.remove(app)
			return
		}
		cpu := []string{"500m", "1", "1500m"}[rnd.IntN(3)]
		note("pod %s needs %s CPUs", app, cpu)
		pods.add(app, cpu)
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
	phases := map[string]v1alpha1.VMPhase{}
	// forgotten is how many VMs the operator may not find again, because they are still being cloned or
	// their node is offline.
	forgotten := 0
	pass := func() {
		if scaling && !gone {
			pods.tick()
		}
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
			if phases[e.Name] != e.Phase {
				note("VM %s is %s: %s", e.Name, e.Phase, e.Message)
				phases[e.Name] = e.Phase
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
		switch rnd.IntN(18) {
		case 0:
			if scaling {
				otherPod()
				break
			}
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
			unknown := ""
			one(func(v *fakeVM) {
				note("VM %d is deleted by hand", v.vmid)
				delete(pve.vms, v.vmid)
				if !has(known, v.cfg["name"]) {
					unknown = v.cfg["name"]
					forgiven[v.node+"/local:iso/"+isoFile(v.cfg["name"])] = true
				}
			})
			pods.forget(unknown)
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
			got.Status = v1alpha1.VMNodePoolStatus{}
			forgotten = len(ours())
			for _, n := range pods.nodes() { // the VM may be about to be deleted
				if !pods.running(n.Name) {
					pods.forget(n.Name)
				}
			}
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
		case 13, 14:
			if scaling {
				otherPod()
			}
		case 15, 16:
			apiTrouble = []int{0, 5, 20, 100}[rnd.IntN(4)]
			note("%d %% of the calls to the API server fail", apiTrouble)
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
	trouble, apiTrouble, badStarts, pve.slow, pve.agentDown = 0, 0, false, false, false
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
		if scaling {
			if what := pods.wrong(st.VMs); what != "" {
				fatal("%s", what)
			}
			want = len(st.VMs)
		}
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
	note("nothing is needed any more")
	change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = ptr(int32(0)) })
	for app := range pods.cpu {
		pods.remove(app)
	}
	settle(0)

	// The next sequence is faster without it.
	if err := k8sClient.Delete(context.Background(), ptr(getNodePool(t, name))); err != nil {
		t.Fatal(err)
	}
	gone = true
	pass()
}
