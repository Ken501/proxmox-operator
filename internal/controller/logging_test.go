package controller

import (
	"context"
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
)

// At info the log tells the story of a VM once, however many passes it takes; debug adds
// its steps.
func TestVMNodePoolLog(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone, pve.agentDown = true, true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "log-config", nil)
	nodePool := validVMNodePool("log", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	nodePool.Spec.VM.CPUType = "host"
	create(t, nodePool)

	var info, debugLines []string
	log := funcr.New(func(_, args string) {
		if strings.Contains(args, `"level"=0`) {
			info = append(info, args)
		} else {
			debugLines = append(debugLines, args)
		}
	}, funcr.Options{Verbosity: debug})
	pass := func() {
		t.Helper()
		if _, err := r.Reconcile(ctrl.LoggerInto(context.Background(), log), ctrl.Request{NamespacedName: types.NamespacedName{Name: nodePool.Name}}); err != nil {
			t.Fatal(err)
		}
	}
	for range 6 {
		pass()
	}
	pve.agentDown = false
	for range 3 {
		pass()
	}
	name := getNodePool(t, nodePool.Name).Status.VMs[0].Name
	want := []string{`"reason"="Creating"`, `"reason"="Started"`, `"reason"="Ready"`}
	var vm []string
	for _, l := range info {
		if strings.Contains(l, `"vm"="`+name+`"`) {
			vm = append(vm, l)
		}
	}
	if len(vm) != len(want) {
		t.Fatalf("%d lines about the VM, want %d:\n%s", len(vm), len(want), strings.Join(vm, "\n"))
	}
	for i, w := range want {
		if !strings.Contains(vm[i], w) || !strings.Contains(vm[i], `"vmid"=`) || !strings.Contains(vm[i], `"node"="pve`) {
			t.Errorf("line %d = %s, want %s with the VMID and node", i, vm[i], w)
		}
	}
	all := strings.Join(info, "\n")
	if !strings.Contains(all, "condition Ready is True: 1/1 VMs ready") {
		t.Errorf("no line for the Ready condition:\n%s", all)
	}
	if got := strings.Join(debugLines, "\n"); !strings.Contains(got, "waiting for the QEMU guest agent") {
		t.Errorf("debug doesn't say what the VM waits for:\n%s", got)
	}
}
