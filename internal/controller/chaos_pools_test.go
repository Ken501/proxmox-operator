package controller

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// TestChaosPools does random things to two node pools that share a Proxmox cluster and a range of
// addresses. No address may be given to two VMs, no pool may touch the other's VMs, and in the end
// both are as their specs say.
func TestChaosPools(t *testing.T) { chaosSeeds(t, 2, chaosPools) }

func chaosPools(t *testing.T, seed uint64) {
	rnd := rand.New(rand.NewPCG(seed, 4))
	pve := newFakeProxmox()
	now := time.Now()
	restart := func() *VMNodePoolReconciler {
		r := newNodePoolReconciler(pve)
		r.Now, r.DrainTimeout = func() time.Time { return now }, 10*time.Minute
		return r
	}
	r := restart()
	static, disks := seed%2 == 0, seed%3 == 0
	pools := []string{fmt.Sprintf("chaosa-%d", seed), fmt.Sprintf("chaosb-%d", seed)}
	cores := map[string]int32{}
	for i, name := range pools {
		np := validVMNodePool(name, readyConfig(t, pve, name+"-config", func(s *v1alpha1.CloudInitConfigSpec) {
			if static {
				net := fmt.Sprintf("10.%d.%d.", seed/250, seed%250)
				s.Network.IPv4 = &v1alpha1.IPv4Spec{Addresses: []string{net + "10-" + net + "17"}, Prefix: 24, Gateway: net + "1"}
			}
			if (seed/4+uint64(i))%2 == 0 {
				s.CloneMode = v1alpha1.CloneLinked
			}
		}).Name)
		np.Spec.Replicas = ptr(int32(1))
		np.Spec.Disruption = v1alpha1.Disruption{Outdated: v1alpha1.OutdatedReplace}
		if disks {
			np.Spec.VM.ExtraDisks = []v1alpha1.ExtraDisk{extraDisk("data", ""), extraDisk("logs", "")}
		}
		cores[name] = 2
		create(t, np)
	}

	var did []string
	note := func(format string, args ...any) {
		did = append(did, now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
	}
	fatal := func(format string, args ...any) {
		t.Helper()
		var conds []string
		for _, name := range pools {
			for _, c := range getNodePool(t, name).Status.Conditions {
				conds = append(conds, fmt.Sprintf("%s %s %s: %s", name, c.Type, c.Status, c.Message))
			}
		}
		t.Fatalf("%s\nconditions: %s\nbefore that:\n%s", fmt.Sprintf(format, args...), strings.Join(conds, "; "), strings.Join(did, "\n"))
	}
	locked := func(f func()) {
		pve.mu.Lock()
		defer pve.mu.Unlock()
		f()
	}
	of := func(pool string) (vms []*fakeVM) {
		for id, v := range pve.vms {
			if !v.template && id != 100 && strings.HasPrefix(v.cfg["name"], pool) {
				vms = append(vms, v)
			}
		}
		slices.SortFunc(vms, func(a, b *fakeVM) int { return a.vmid - b.vmid })
		return vms
	}
	all := func() []*fakeVM { return append(of(pools[0]), of(pools[1])...) }
	change := func(name string, f func(*v1alpha1.VMNodePool)) {
		got := getNodePool(t, name)
		f(&got)
		if err := k8sClient.Update(context.Background(), &got); err != nil {
			fatal("update: %v", err)
		}
	}
	trouble, apiTrouble, badStarts := 0, 0, false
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
	unreliable := func() { r.Client, r.Reader = flaky, flaky }
	unreliable()
	pve.before = func(call string) {
		if !strings.HasPrefix(call, "Resources") && !strings.HasPrefix(call, "VMConfig") && !strings.HasPrefix(call, "Guest") && !strings.HasPrefix(call, "Storages") {
			note("%.130s", call)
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
			note("%.90s fails", call)
		}
	}
	pve.startExit = func(vmid int) string {
		if badStarts && rnd.IntN(2) == 0 {
			pve.vms[vmid].running = false
			note("start %d fails", vmid)
			return "start failed: QEMU exited with code 1"
		}
		return "OK"
	}
	phases := map[string]v1alpha1.VMPhase{}
	pass := func() {
		order := slices.Clone(pools)
		if rnd.IntN(2) == 0 {
			slices.Reverse(order)
		}
		for _, name := range order {
			if err := reconcileOnce(t, r, name); err != nil {
				note("pass of %s: %v", name, err)
			}
			for _, e := range getNodePool(t, name).Status.VMs {
				if !strings.HasPrefix(e.Name, name) {
					fatal("%s has VM %s", name, e.Name)
				}
				if phases[e.Name] != e.Phase {
					note("VM %s (%d) is %s: %s", e.Name, e.VMID, e.Phase, e.Message)
					phases[e.Name] = e.Phase
				}
			}
			locked(func() {
				taken := map[string]*fakeVM{}
				for _, v := range all() {
					address, _ := recordedAddresses(v.cfg)
					if address == "" {
						continue
					}
					if other, ok := taken[address]; ok {
						// Unavoidable after a lost status, but only one of them may run.
						if v.running && other.running {
							fatal("VMs %d and %d both run with %s", other.vmid, v.vmid, address)
						}
					}
					if v.running || taken[address] == nil {
						taken[address] = v
					}
				}
				if pve.vms[100] == nil || pve.vms[9000] == nil || pve.vms[9001] == nil {
					fatal("a VM of others is gone")
				}
			})
		}
		now = now.Add(time.Duration(5+rnd.IntN(56)) * time.Second)
	}

	forgiven := map[string]bool{} // ISOs that the operator can't know of
	orphans := func() (isos []string) {
		locked(func() {
			for id := range pve.isos {
				if !forgiven[id] && !slices.ContainsFunc(all(), func(v *fakeVM) bool { return strings.HasSuffix(id, "/"+isoFile(v.cfg["name"])) }) {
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
	for range 60 {
		name := pools[rnd.IntN(2)]
		switch rnd.IntN(15) {
		case 0, 1:
			n := int32(rnd.IntN(4))
			note("scale %s to %d", name, n)
			change(name, func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = &n })
		case 2:
			trouble = []int{0, 5, 30, 100}[rnd.IntN(4)]
			note("%d %% of the calls fail", trouble)
		case 3:
			note("the operator restarts")
			r = restart()
			unreliable()
			forgive()
		case 4:
			known := append(getNodePool(t, pools[0]).Status.VMs, getNodePool(t, pools[1]).Status.VMs...)
			locked(func() {
				if vms := all(); len(vms) > 0 {
					if v := vms[rnd.IntN(len(vms))]; v.cfg["lock"] == "" {
						note("VM %d is deleted by hand", v.vmid)
						delete(pve.vms, v.vmid)
						if !has(known, v.cfg["name"]) {
							forgiven[v.node+"/local:iso/"+isoFile(v.cfg["name"])] = true
						}
					}
				}
			})
		case 5:
			badStarts = !badStarts
			note("bad starts: %v", badStarts)
		case 6:
			cores[name]++
			note("%s: %d cores", name, cores[name])
			change(name, func(np *v1alpha1.VMNodePool) { np.Spec.VM.Cores = cores[name] })
		case 7:
			note("the status of %s is lost", name)
			got := getNodePool(t, name)
			got.Status = v1alpha1.VMNodePoolStatus{}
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
		case 11, 12:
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

	trouble, apiTrouble, badStarts, pve.slow = 0, 0, false, false
	locked(func() {
		for i := range pve.nodes {
			pve.nodes[i].Status = "online"
		}
	})
	note("calm")
	// wrong says what isn't as the specs say.
	wrong := func() string {
		for _, name := range pools {
			np := getNodePool(t, name)
			vms, want := of(name), int(*np.Spec.Replicas)
			if len(np.Status.VMs) != want || len(vms) != want {
				return fmt.Sprintf("%s has %d VMs in the status and %d in Proxmox, want %d", name, len(np.Status.VMs), len(vms), want)
			}
			for _, v := range vms {
				i := slices.IndexFunc(np.Status.VMs, func(e v1alpha1.VMStatus) bool { return int(e.VMID) == v.vmid })
				if i < 0 {
					return fmt.Sprintf("VM %d isn't in the status", v.vmid)
				}
				e := np.Status.VMs[i]
				address, _ := recordedAddresses(v.cfg)
				if e.Phase != v1alpha1.VMPhaseReady || len(e.Outdated) > 0 || !v.running || v.cfg["cores"] != fmt.Sprint(cores[name]) || e.AssignedAddress != address || (address != "") != static {
					return fmt.Sprintf("VM %d is %+v, with %v", v.vmid, e, v.cfg)
				}
				var serials []string
				for key, value := range v.cfg {
					if _, s, ok := strings.Cut(value, "serial="); ok && strings.HasPrefix(key, "scsi") {
						serial, _, _ := strings.Cut(s, ",")
						serials = append(serials, serial)
					}
				}
				slices.Sort(serials)
				if got := strings.Join(serials, " "); disks && got != "data logs" || !disks && got != "" {
					return fmt.Sprintf("VM %d has the disks %q: %v", v.vmid, got, v.cfg)
				}
			}
		}
		if left := orphans(); len(left) > 0 {
			return fmt.Sprintf("ISOs without a VM: %v", left)
		}
		return ""
	}
	settle := func() {
		what, good := "", 0
		for range 200 {
			pve.completeClones()
			pve.completeTasks("OK")
			pass()
			if what = wrong(); what != "" {
				good = 0
			} else if good++; good == 5 {
				return
			}
		}
		fatal("%s", what)
	}
	settle()
	note("nothing is needed any more")
	for _, name := range pools {
		change(name, func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = ptr(int32(0)) })
	}
	settle()
	for _, name := range pools {
		if err := k8sClient.Delete(context.Background(), ptr(getNodePool(t, name))); err != nil {
			t.Fatal(err)
		}
		_ = reconcileOnce(t, r, name)
	}
}
