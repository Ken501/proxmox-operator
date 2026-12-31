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

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// TestChaosClones does random things to a VMTemplate and the node pool that clones its templates,
// while Proxmox and the API server fail now and then. In the end every VM comes from a current
// template, and the old templates are gone.
func TestChaosClones(t *testing.T) { chaosSeeds(t, 2, chaosClones) }

func chaosClones(t *testing.T, seed uint64) {
	ctx := context.Background()
	rnd := rand.New(rand.NewPCG(seed, 6))
	name, tplName := fmt.Sprintf("chaosclones-%d", seed), fmt.Sprintf("chaosimage-%d", seed)
	tt := newTemplateTest(t, tplName, func(s *v1alpha1.VMTemplateSpec) { s.Nodes = []string{"pve1", "pve2"} })
	pve := tt.pve
	cic := validCloudInitConfig(name)
	cic.Spec.Template.Name = tplName
	if seed%2 == 0 {
		cic.Spec.CloneMode = v1alpha1.CloneLinked
	}
	create(t, cic)
	np := validVMNodePool(name, name)
	np.Spec.Replicas = ptr(int32(2))
	np.Spec.Disruption = v1alpha1.Disruption{Outdated: v1alpha1.OutdatedReplace}
	create(t, np)

	var did []string
	note := func(format string, args ...any) {
		did = append(did, tt.now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
	}
	fatal := func(format string, args ...any) {
		t.Helper()
		var conds []string
		for _, c := range append(getNodePool(t, name).Status.Conditions, tt.get().Status.Conditions...) {
			conds = append(conds, fmt.Sprintf("%s %s: %s", c.Type, c.Status, c.Message))
		}
		t.Fatalf("%s\nconditions: %s\nbefore that:\n%s", fmt.Sprintf(format, args...), strings.Join(conds, "; "), strings.Join(did, "\n"))
	}
	locked := func(f func()) {
		pve.mu.Lock()
		defer pve.mu.Unlock()
		f()
	}
	// of returns the pool's VMs, or the VMTemplate's.
	of := func(prefix string) (vms []*fakeVM) {
		for id, v := range pve.vms {
			if id != 100 && id < 9000 && strings.HasPrefix(v.cfg["name"], prefix) {
				vms = append(vms, v)
			}
		}
		slices.SortFunc(vms, func(a, b *fakeVM) int { return a.vmid - b.vmid })
		return vms
	}
	forgiven := map[string]bool{} // files that the operator can't know of any more
	left := func() (files []string) {
		locked(func() {
			for id := range pve.isos {
				if !forgiven[id] && !slices.ContainsFunc(of(name), func(v *fakeVM) bool { return strings.HasSuffix(id, "/"+isoFile(v.cfg["name"])) }) {
					files = append(files, id)
				}
			}
		})
		return files
	}
	forgive := func() {
		for _, id := range left() {
			forgiven[id] = true
		}
	}

	trouble, apiTrouble := 0, 0
	flaky := flakyClient{k8sClient, func(what string, obj any) (error, error) {
		if rnd.IntN(100) >= apiTrouble {
			return nil, nil
		}
		err := fmt.Errorf("no answer to %s %T", what, obj)
		if rnd.IntN(2) == 0 {
			note("%v", err)
			if _, ok := obj.(*v1alpha1.VMTemplate); ok && what == "status" {
				forgive() // a download it has just started
			}
			return err, nil
		}
		note("%v, but it's done", err)
		return nil, err
	}}
	pve.before = func(call string) {
		if !strings.HasPrefix(call, "Resources") && !strings.HasPrefix(call, "VMConfig") && !strings.HasPrefix(call, "Storages") && !strings.HasPrefix(call, "Guest") {
			note("%.110s", call)
		}
		pve.err, pve.updateErr = nil, nil
		if rnd.IntN(100) >= trouble {
			return
		}
		if rnd.IntN(2) == 0 {
			pve.err = errors.New("something went wrong")
			note("%.90s fails", call)
		} else {
			pve.updateErr = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		}
	}
	var pools *VMNodePoolReconciler
	var configs *CloudInitConfigReconciler
	restart := func() {
		pools = newNodePoolReconciler(pve)
		pools.Client, pools.Reader = flaky, flaky
		pools.Now, pools.DrainTimeout = func() time.Time { return tt.now }, 10*time.Minute
		configs = &CloudInitConfigReconciler{Client: flaky, Proxmox: pve, BuildTemplates: true}
		tt.r.Client, tt.r.Reader = flaky, flaky
	}
	restart()

	phases, longest := map[string]string{}, 56 // seconds between two passes
	pass := func() {
		req := ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}
		passes := []func(){
			func() {
				if err := reconcileOnce(t, pools, name); err != nil {
					note("pass of the pool: %.250v", err)
				}
			},
			func() {
				if _, err := configs.Reconcile(ctx, req); err != nil {
					note("pass of the CloudInitConfig: %.200v", err)
				}
			},
			func() {
				if _, err := tt.r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: tplName}}); err != nil {
					note("pass of the VMTemplate: %.200v", err)
				}
			},
		}
		rnd.Shuffle(len(passes), func(i, j int) { passes[i], passes[j] = passes[j], passes[i] })
		for _, f := range passes {
			f()
		}
		tt.now = tt.now.Add(time.Duration(5+rnd.IntN(longest)) * time.Second)
		is := map[string]string{}
		for _, e := range getNodePool(t, name).Status.VMs {
			is[fmt.Sprintf("VM %s (%d)", e.Name, e.VMID)] = fmt.Sprintf("%s: %s %v", e.Phase, e.Message, e.Outdated)
		}
		for _, b := range tt.get().Status.Templates {
			is[fmt.Sprintf("template %d on %s", b.VMID, b.Node)] = fmt.Sprintf("%s: %s", b.Phase, b.Message)
		}
		for what, state := range is {
			if phases[what] != state {
				phases[what] = state
				note("%s is %s", what, state)
			}
		}
		locked(func() {
			if pve.vms[100] == nil || pve.vms[9000] == nil || pve.vms[9001] == nil {
				t.Fatalf("a VM of others is gone\n%s", strings.Join(did, "\n"))
			}
		})
	}

	change := func(f func(*v1alpha1.VMNodePool)) {
		got := getNodePool(t, name)
		f(&got)
		if err := k8sClient.Update(ctx, &got); err != nil {
			fatal("update: %v", err)
		}
	}
	for range 80 {
		switch rnd.IntN(17) {
		case 0, 1, 2:
			sum := []string{sumA, sumB}[rnd.IntN(2)]
			note("image %.12s", sum)
			tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = sum })
		case 3:
			nodes := [][]string{{"pve1"}, {"pve2", "pve3"}, {"pve1", "pve2", "pve3"}, nil}[rnd.IntN(4)]
			note("nodes %v", nodes)
			tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Nodes = nodes })
		case 4, 5:
			n := int32(rnd.IntN(4))
			note("scale to %d", n)
			change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = &n })
		case 6:
			trouble = []int{0, 5, 30, 100}[rnd.IntN(4)]
			note("%d %% of the calls to Proxmox fail", trouble)
		case 7:
			apiTrouble = []int{0, 5, 20, 100}[rnd.IntN(4)]
			note("%d %% of the calls to the API server fail", apiTrouble)
		case 8:
			note("the operator restarts")
			restart()
			forgive()
		case 9:
			prefix := []string{name, tplName}[rnd.IntN(2)]
			locked(func() {
				vms := slices.DeleteFunc(of(prefix), func(v *fakeVM) bool {
					return slices.ContainsFunc(of(name), func(c *fakeVM) bool {
						return strings.Contains(c.cfg["scsi0"], fmt.Sprintf(":base-%d-", v.vmid)) || c.cfg["lock"] == "clone" && (c == v || c.cloneOf == v.vmid)
					})
				})
				if len(vms) > 0 {
					v := vms[rnd.IntN(len(vms))]
					note("VM %d is deleted by hand", v.vmid)
					delete(pve.vms, v.vmid)
				}
			})
		case 10:
			node := &pve.nodes[rnd.IntN(len(pve.nodes))]
			locked(func() {
				node.Status = map[bool]string{true: "offline", false: "online"}[node.Status == "online"]
				note("%s is %s", node.Node, node.Status)
			})
		case 11:
			pve.slow = !pve.slow
			note("slow tasks: %v", pve.slow)
		case 12:
			note("tasks end with an error")
			pve.completeTasks("something went wrong")
		case 13:
			note("an hour passes")
			tt.now = tt.now.Add(time.Hour)
		}
		if rnd.IntN(3) > 0 {
			pve.completeClones()
		}
		if rnd.IntN(3) > 0 {
			pve.completeTasks("OK")
		}
		pass()
	}

	trouble, apiTrouble, pve.slow = 0, 0, false
	locked(func() {
		for i := range pve.nodes {
			pve.nodes[i].Status = "online"
		}
	})
	note("calm")
	longest = 300 // old templates stay for an hour
	wrong := func() string {
		np, vmt := getNodePool(t, name), tt.get()
		want := vmt.Spec.Nodes
		if len(want) == 0 {
			want = []string{"pve1", "pve2", "pve3"}
		}
		current := map[string]bool{}
		var on []string
		for _, v := range of(tplName) {
			on = append(on, v.node)
			current[fmt.Sprintf("%s (%d)", tplName, v.vmid)] = true
			if !v.template || descriptionValues(v.cfg["description"])[descImage] != vmt.Spec.Image.Checksum {
				return fmt.Sprintf("template %d is %v", v.vmid, v.cfg)
			}
		}
		slices.Sort(on)
		if !slices.Equal(on, want) || len(vmt.Status.Templates) != len(want) {
			return fmt.Sprintf("templates on %v, want them on %v", on, want)
		}
		vms, n := of(name), int(*np.Spec.Replicas)
		if len(vms) != n || len(np.Status.VMs) != n {
			return fmt.Sprintf("%d VMs in the status and %d in Proxmox, want %d", len(np.Status.VMs), len(vms), n)
		}
		for _, e := range np.Status.VMs {
			v := pve.vms[int(e.VMID)]
			if v == nil || !v.running || e.Phase != v1alpha1.VMPhaseReady || len(e.Outdated) > 0 {
				return fmt.Sprintf("VM %+v", e)
			}
			if from := originOf(v.cfg["description"])[v1alpha1.TemplateAnnotation]; !current[from] {
				return fmt.Sprintf("VM %s comes from %s, want one of %v", e.Name, from, current)
			}
		}
		if files := left(); len(files) > 0 {
			return fmt.Sprintf("%v are left", files)
		}
		return ""
	}
	settle := func() {
		what, good := "", 0
		for range 500 {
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
	change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = ptr(int32(0)) })
	settle()
	if err := k8sClient.Delete(ctx, ptr(getNodePool(t, name))); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Delete(ctx, cic); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Delete(ctx, tt.get()); err != nil {
		t.Fatal(err)
	}
	for range 200 { // a template that has just been cloned stays for a while
		if len(of("chaos")) == 0 {
			return
		}
		pve.completeTasks("OK")
		_ = reconcileOnce(t, pools, name)
		tt.now = tt.now.Add(time.Minute)
		_, _ = tt.r.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: tplName}})
	}
	t.Fatalf("%d VMs are left\n%s", len(of("chaos")), strings.Join(did, "\n"))
}
