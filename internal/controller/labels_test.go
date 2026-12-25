package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func TestVMLabels(t *testing.T) {
	nodePool := validVMNodePool("workers", strings.Repeat("a", 64))
	got := formatLabels(vmLabels(nodePool, v1alpha1.VMStatus{Name: "workers-a", VMID: 112, Node: "pve1"}, 4, 8192))
	// The CloudInitConfig's name is too long for a label.
	want := "pvekit.dev/cpu=4,pvekit.dev/memory=8192,pvekit.dev/proxmox-node=pve1,pvekit.dev/vmid=112,pvekit.dev/vmnodepool=workers"
	if got != want {
		t.Errorf("labels = %s, want %s", got, want)
	}
}

// The labels of a VM's node follow the VM. Other labels, and other nodes, are left alone.
func TestLabelNodes(t *testing.T) {
	pve, r, node := drainSetup(t, "labels")
	r.LabelNodes = true
	r.ResyncPeriod = 10 * time.Minute
	now := time.Now()
	r.Now = func() time.Time { return now }
	other := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "labels-other", Labels: map[string]string{"a": "b"}}}
	create(t, other)
	labels := func(name string) map[string]string {
		t.Helper()
		var n corev1.Node
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &n); err != nil {
			t.Fatal(err)
		}
		return n.Labels
	}
	before := len(labels(node.Name))

	mustReconcile(t, r, "labels")
	e := getNodePool(t, "labels").Status.VMs[0]
	got := labels(node.Name)
	if got[proxmoxNodeLabel] != e.Node || got[configLabel] != "labels-config" || got[cpuLabel] == "" || got[memoryLabel] == "" || got[vmidLabel] == "" {
		t.Errorf("labels = %v", got)
	}
	if want := before + 5; len(got) != want {
		t.Errorf("%d labels, want %d: %v", len(got), want, got)
	}

	// The VM moves to another Proxmox node.
	to := "pve1"
	if e.Node == to {
		to = "pve3"
	}
	pve.vms[int(e.VMID)].node = to
	mustReconcile(t, r, "labels")
	if got := labels(node.Name)[proxmoxNodeLabel]; got != to {
		t.Errorf("%s = %s after the VM moved to %s", proxmoxNodeLabel, got, to)
	}

	// Someone removes a label: it's back after the next check.
	var n corev1.Node
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: node.Name}, &n); err != nil {
		t.Fatal(err)
	}
	delete(n.Labels, vmidLabel)
	if err := k8sClient.Update(context.Background(), &n); err != nil {
		t.Fatal(err)
	}
	now = now.Add(r.ResyncPeriod)
	mustReconcile(t, r, "labels")
	if labels(node.Name)[vmidLabel] == "" {
		t.Errorf("%s wasn't set again", vmidLabel)
	}
	if got := labels(other.Name); len(got) != 1 {
		t.Errorf("labels of another node = %v", got)
	}
}
