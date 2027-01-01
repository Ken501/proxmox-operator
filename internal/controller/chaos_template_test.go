package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/cloudinit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// TestChaosTemplate does random things to a VMTemplate and its Proxmox, as TestChaos does to a
// node pool. In the end, every node must have its template and nothing else be left.
func TestChaosTemplate(t *testing.T) { chaosSeeds(t, 4, chaosTemplate) }

func chaosTemplate(t *testing.T, seed uint64) {
	rnd := rand.New(rand.NewPCG(seed, 2))
	name := fmt.Sprintf("chaostpl-%d", seed)
	tt := newTemplateTest(t, name, func(s *v1alpha1.VMTemplateSpec) { s.Nodes = []string{"pve1", "pve2"} })
	pve := tt.pve

	var did []string
	note := func(format string, args ...any) {
		did = append(did, tt.now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
	}
	fatal := func(format string, args ...any) {
		t.Helper()
		var vmt v1alpha1.VMTemplate
		_ = k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &vmt)
		t.Fatalf("%s\nstatus: %+v\nbefore that:\n%s", fmt.Sprintf(format, args...), vmt.Status, strings.Join(did, "\n"))
	}
	locked := func(f func()) {
		pve.mu.Lock()
		defer pve.mu.Unlock()
		f()
	}
	ours := func() (vms []*fakeVM) {
		for id, v := range pve.vms {
			if id != 100 && id < 9000 {
				vms = append(vms, v)
			}
		}
		slices.SortFunc(vms, func(a, b *fakeVM) int { return a.vmid - b.vmid })
		return vms
	}

	// Images that are being downloaded when the status is lost, or isn't stored, aren't known any more.
	forgiven := map[string]bool{}
	left := func() (files []string) {
		for file := range pve.isos {
			if !forgiven[file] {
				files = append(files, file)
			}
		}
		return files
	}
	forgive := func() {
		for _, file := range left() {
			if strings.Contains(file, ":import/") {
				forgiven[file] = true
			}
		}
	}

	trouble, answer := 0, cloudinit.PreparedName
	pve.hostName = func(int, string) (string, error) { return answer, nil }
	apiTrouble := 0 // the share of calls to the API server that fail, in percent
	flaky := flakyClient{k8sClient, func(what string, obj any) (error, error) {
		if rnd.IntN(100) >= apiTrouble {
			return nil, nil
		}
		err := fmt.Errorf("no answer to %s %T", what, obj)
		if rnd.IntN(2) == 0 {
			note("%v", err)
			if what == "status" {
				locked(forgive)
			}
			return err, nil
		}
		note("%v, but it's done", err)
		return nil, err
	}}
	tt.r.Client, tt.r.Reader = flaky, flaky
	twice := 0 // a VM that was started while it ran
	pve.before = func(call string) {
		if !strings.HasPrefix(call, "Resources") && !strings.HasPrefix(call, "VMConfig") && !strings.HasPrefix(call, "Storages") && !strings.HasPrefix(call, "Guest") {
			note("%.130s", call)
		}
		twice = cmp.Or(twice, pve.startsRunning(call))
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
			note("%.60s fails", call)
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
	phases := map[string]string{}
	pass := func() {
		if _, err := tt.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
			note("pass: %v", err)
		}
		if twice != 0 {
			fatal("VM %d is started, but it runs", twice)
		}
		tt.now = tt.now.Add(time.Duration(5+rnd.IntN(56)) * time.Second)
		var vmt v1alpha1.VMTemplate
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &vmt); client.IgnoreNotFound(err) != nil {
			t.Fatal(err)
		}
		for _, b := range vmt.Status.Templates {
			key, is := fmt.Sprintf("%s %d", b.Node, b.VMID), fmt.Sprintf("%s: %s", b.Phase, b.Message)
			if phases[key] != is {
				phases[key] = is
				note("%s is %s", key, is)
			}
		}
		if pve.vms[100] == nil || pve.vms[9000] == nil || pve.vms[9001] == nil {
			fatal("a VM of others is gone")
		}
		if n := len(ours()); n > 12 {
			fatal("%d VMs", n)
		}
	}

	for range 80 {
		switch rnd.IntN(20) {
		case 0, 1:
			sum := []string{sumA, sumB}[rnd.IntN(2)]
			note("image %.12s", sum)
			tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Image.Checksum = sum })
		case 2, 3:
			data := []string{"", "#cloud-config\npackages: [nginx]\n", "#cloud-config\npackages: [curl]\n"}[rnd.IntN(3)]
			note("prepare: %q", data)
			tt.update(func(v *v1alpha1.VMTemplate) {
				v.Spec.Prepare = nil
				if data != "" {
					v.Spec.Prepare = &v1alpha1.TemplatePreparation{UserData: data, ISOStorage: "local", Network: v1alpha1.NetworkSpec{Bridge: "vmbr1"}}
				}
			})
		case 4:
			nodes := [][]string{{"pve1"}, {"pve2", "pve3"}, {"pve1", "pve2", "pve3"}, nil}[rnd.IntN(4)]
			note("nodes %v", nodes)
			tt.update(func(v *v1alpha1.VMTemplate) { v.Spec.Nodes = nodes })
		case 5, 6:
			trouble = []int{0, 5, 30, 100}[rnd.IntN(4)]
			note("%d %% of the calls fail", trouble)
		case 7:
			locked(func() {
				if vms := ours(); len(vms) > 0 {
					v := vms[rnd.IntN(len(vms))]
					note("VM %d is deleted by hand", v.vmid)
					delete(pve.vms, v.vmid)
					// The ISO as well: only the VM knew of it.
					delete(pve.isos, v.node+"/local:iso/"+prepareISO(&v1alpha1.BuiltTemplate{VMID: int32(v.vmid)}, name))
				}
			})
		case 8:
			note("the status is lost")
			locked(forgive)
			vmt := tt.get()
			vmt.Status = v1alpha1.VMTemplateStatus{}
			if err := k8sClient.Status().Update(context.Background(), vmt); err != nil {
				fatal("status: %v", err)
			}
		case 9:
			node := &pve.nodes[rnd.IntN(len(pve.nodes))]
			node.Status = map[bool]string{true: "offline", false: "online"}[node.Status == "online"]
			note("%s is %s", node.Node, node.Status)
		case 10:
			pve.slow = !pve.slow
			note("slow tasks: %v", pve.slow)
		case 11:
			note("tasks end with an error")
			pve.completeTasks("something went wrong")
		case 12:
			badStarts = !badStarts
			note("bad starts: %v", badStarts)
		case 13:
			answer = []string{"still at it", cloudinit.PrepareFailedName, cloudinit.PreparedName}[rnd.IntN(3)]
			note("VMs being prepared say %q", answer)
		case 14:
			pve.badImage = !pve.badImage
			note("bad image: %v", pve.badImage)
		case 18, 19:
			pve.oldList = !pve.oldList
			note("Proxmox lists running VMs as stopped: %v", pve.oldList)
		case 15, 16:
			apiTrouble = []int{0, 5, 20, 100}[rnd.IntN(4)]
			note("%d %% of the calls to the API server fail", apiTrouble)
		}
		if rnd.IntN(3) > 0 {
			pve.completeTasks("OK")
		}
		pass()
	}

	trouble, apiTrouble, badStarts, pve.slow, pve.badImage, pve.oldList, answer = 0, 0, false, false, false, false, cloudinit.PreparedName
	for i := range pve.nodes {
		pve.nodes[i].Status = "online"
	}
	note("calm")
	settle := func() {
		for range 400 {
			pve.completeTasks("OK")
			pass()
		}
	}
	settle()
	vmt := tt.get()
	want := vmt.Spec.Nodes
	if len(want) == 0 {
		want = []string{"pve1", "pve2", "pve3"}
	}
	var got []string
	for _, v := range ours() {
		got = append(got, v.node)
		values := descriptionValues(v.cfg["description"])
		if !v.template || v.running || v.cfg["name"] != name || v.cfg["tags"] != templateTag || v.cfg["ide2"] != "" || values[descImage] != vmt.Spec.Image.Checksum || values[descPreparation] != preparation(vmt) {
			fatal("VM %d is %+v", v.vmid, v)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) || len(vmt.Status.Templates) != len(want) {
		fatal("templates on %v, want them on %v", got, want)
	}
	tt.want(vmt, v1alpha1.ReasonReady)
	if files := left(); len(files) > 0 {
		fatal("%v are left", files)
	}

	note("it is deleted")
	if err := k8sClient.Delete(context.Background(), vmt); err != nil {
		t.Fatal(err)
	}
	settle()
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, vmt); !apierrors.IsNotFound(err) {
		fatal("it is still there: %v", err)
	}
	if len(ours()) > 0 || len(left()) > 0 {
		fatal("%d VMs and %d files are left", len(ours()), len(left()))
	}
}
