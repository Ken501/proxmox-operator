package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// setPaused sets the annotation on obj; "" removes it.
func setPaused(t *testing.T, obj client.Object, value string) {
	t.Helper()
	base := obj.DeepCopyObject().(client.Object)
	a := map[string]string{}
	if value != "" {
		a[v1alpha1.PausedAnnotation] = value
	}
	obj.SetAnnotations(a)
	if err := k8sClient.Patch(context.Background(), obj, client.MergeFrom(base)); err != nil {
		t.Fatal(err)
	}
}

// writes returns the calls that change something in Proxmox.
func writes(pve *fakeProxmox) []string {
	return slices.DeleteFunc(slices.Clone(pve.calls), func(c string) bool {
		return !slices.ContainsFunc([]string{"Clone", "Update", "Resize", "Start", "Stop", "Delete", "Upload"}, func(p string) bool { return strings.HasPrefix(c, p) })
	})
}

func TestIsPaused(t *testing.T) {
	for value, want := range map[string]bool{"true": true, "false": false, "True": true, "yes": true, "ture": true, "": true} {
		np := &v1alpha1.VMNodePool{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{v1alpha1.PausedAnnotation: value}}}
		if got := isPaused(np); got != want {
			t.Errorf("isPaused with %q = %v, want %v", value, got, want)
		}
	}
	if isPaused(&v1alpha1.VMNodePool{}) {
		t.Error("paused without the annotation")
	}
}

// A paused node pool is only watched, whatever happens to it and its VMs.
func TestVMNodePoolPaused(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	now := time.Now().Truncate(time.Second)
	r.Now = func() time.Time { return now }
	cic := readyConfig(t, pve, "paused-config", nil)
	nodePool := validVMNodePool("paused", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(3))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	got := getNodePool(t, nodePool.Name)
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
	drainEvents(r)

	setPaused(t, &got, "true")
	pve.calls = nil
	off, gone := got.Status.VMs[0], got.Status.VMs[1]
	pve.vms[int(off.VMID)].running = false
	delete(pve.vms, int(gone.VMID))
	got.Spec.Replicas = ptr(int32(5))
	if err := k8sClient.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		mustReconcile(t, r, nodePool.Name)
	}
	got = getNodePool(t, nodePool.Name)
	if w := writes(pve); len(w) > 0 {
		t.Fatalf("a paused node pool changed Proxmox: %v", w)
	}
	if ev := drainEvents(r); ev != "" {
		t.Errorf("events of a paused node pool = %s", ev)
	}
	c := expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonPaused)
	if !strings.Contains(c.Message, "1/5 VMs ready") || !strings.Contains(c.Message, v1alpha1.PausedAnnotation) {
		t.Errorf("message = %q", c.Message)
	}
	if len(got.Status.VMs) != 3 || got.Status.VMs[0].Message != poweredOff || got.Status.VMs[1].Phase != v1alpha1.VMPhaseFailed || got.Status.VMs[2].Phase != v1alpha1.VMPhaseReady {
		t.Errorf("status.vms = %+v", got.Status.VMs)
	}

	// A VM that someone starts by hand, long after the operator last did, is no failure.
	now = now.Add(3 * time.Hour)
	pve.vms[int(off.VMID)].running = true
	pve.agentDown = true
	drainEvents(r)
	mustReconcile(t, r, nodePool.Name)
	if e := getNodePool(t, nodePool.Name).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseStarting || e.Message != noAddress || !e.StartedAt.Time.Equal(now) {
		t.Errorf("VM started by hand = %+v", e)
	}
	pve.agentDown = false
	mustReconcile(t, r, nodePool.Name)
	if e := getNodePool(t, nodePool.Name).Status.VMs[0]; e.Phase != v1alpha1.VMPhaseReady || e.Message != "" {
		t.Errorf("VM with an address = %+v", e)
	}
	if ev := drainEvents(r); strings.Contains(ev, "VMFailed") {
		t.Errorf("events = %s", ev)
	}

	// Proxmox may be down for the maintenance: that is reported, but not an error.
	pve.err = errProxmoxDown
	mustReconcile(t, r, nodePool.Name)
	if c := expectReady(t, getNodePool(t, nodePool.Name), metav1.ConditionFalse, v1alpha1.ReasonPaused); !strings.Contains(c.Message, errProxmoxDown.Error()) {
		t.Errorf("message = %q", c.Message)
	}
	pve.err = nil

	// Resumed, it repairs everything.
	got = getNodePool(t, nodePool.Name)
	setPaused(t, &got, "")
	for range 8 {
		mustReconcile(t, r, nodePool.Name)
	}
	got = getNodePool(t, nodePool.Name)
	expectReady(t, got, metav1.ConditionTrue, v1alpha1.ReasonReady)
	if len(got.Status.VMs) != 5 || len(ownedVMs(pve)) != 5 || len(pve.isos) != 5 {
		t.Errorf("resumed: %d in the status, VMs %v, %d ISOs; want 5 each", len(got.Status.VMs), ownedVMs(pve), len(pve.isos))
	}
}

// Deleting a paused node pool waits, and a drain that was under way starts again.
func TestVMNodePoolPausedDeletion(t *testing.T) {
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "paused-del-config", nil)
	nodePool := validVMNodePool("paused-del", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	got := getNodePool(t, nodePool.Name)
	setPaused(t, &got, "true")
	pve.calls = nil
	if err := k8sClient.Delete(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, r, nodePool.Name)
	mustReconcile(t, r, nodePool.Name)
	got = getNodePool(t, nodePool.Name)
	if w := writes(pve); len(w) > 0 || len(ownedVMs(pve)) != 1 {
		t.Fatalf("a paused node pool changed Proxmox: %v", w)
	}
	if c := expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonPaused); !strings.Contains(c.Message, "its 1 VM(s) are deleted when it isn't paused anymore") {
		t.Errorf("message = %q", c.Message)
	}

	old := metav1.NewTime(time.Now().Add(-time.Hour))
	got.Status.VMs[0].Phase, got.Status.VMs[0].DrainStartedAt = v1alpha1.VMPhaseDeleting, &old
	if err := k8sClient.Status().Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, r, nodePool.Name)
	got = getNodePool(t, nodePool.Name)
	if e := got.Status.VMs[0]; e.DrainStartedAt != nil || e.Message != halfGone {
		t.Errorf("VM being deleted = %+v", e)
	}

	setPaused(t, &got, "false")
	for range 4 {
		mustReconcile(t, r, nodePool.Name)
	}
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: nodePool.Name}, &got); err == nil || len(ownedVMs(pve)) != 0 || len(pve.isos) != 0 {
		t.Errorf("resumed: node pool still there: %v, VMs %v, %d ISOs", err == nil, ownedVMs(pve), len(pve.isos))
	}
}

// A node pool paused from the start creates nothing, and can be deleted at once.
func TestVMNodePoolPausedFromTheStart(t *testing.T) {
	pve := newFakeProxmox()
	r := newNodePoolReconciler(pve)
	cic := readyConfig(t, pve, "paused-new-config", nil)
	nodePool := validVMNodePool("paused-new", cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	nodePool.Annotations = map[string]string{v1alpha1.PausedAnnotation: "true"}
	create(t, nodePool)
	mustReconcile(t, r, nodePool.Name)
	got := getNodePool(t, nodePool.Name)
	if w := writes(pve); len(w) > 0 || len(got.Finalizers) > 0 {
		t.Errorf("writes %v, finalizers %v", w, got.Finalizers)
	}
	expectReady(t, got, metav1.ConditionFalse, v1alpha1.ReasonPaused)
}

// A paused CloudInitConfig is still checked, but isn't Ready.
func TestCloudInitConfigPaused(t *testing.T) {
	pve := newFakeProxmox()
	r := &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve, ResyncPeriod: time.Minute}
	cic := validCloudInitConfig("paused-cic")
	cic.Annotations = map[string]string{v1alpha1.PausedAnnotation: "true"}
	create(t, cic)
	ready := func() metav1.Condition {
		t.Helper()
		if err := reconcileOnce(t, r, cic.Name); err != nil {
			t.Fatal(err)
		}
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: cic.Name}, cic); err != nil {
			t.Fatal(err)
		}
		return condition(t, cic.Status.Conditions, v1alpha1.ConditionReady)
	}
	if c := ready(); c.Reason != v1alpha1.ReasonPaused || !strings.Contains(c.Message, "storages are usable") || len(cic.Status.Templates) != 2 {
		t.Errorf("paused: %+v, templates %v", c, cic.Status.Templates)
	}
	pve.err = errProxmoxDown
	if c := ready(); c.Reason != v1alpha1.ReasonPaused || !strings.Contains(c.Message, errProxmoxDown.Error()) || len(cic.Status.Templates) != 2 {
		t.Errorf("paused without Proxmox: %+v, templates %v", c, cic.Status.Templates)
	}
	pve.err = nil
	setPaused(t, cic, "")
	if c := ready(); c.Status != metav1.ConditionTrue {
		t.Errorf("resumed: %+v", c)
	}
}

// A paused HostConfig starts no Job, but records the result of one that runs.
func TestHostConfigPaused(t *testing.T) {
	r := hostConfigReconciler()
	now := time.Now()
	r.Now = func() time.Time { return now }
	hc := newHostConfig("paused-hc", nil)
	hc.Annotations = map[string]string{v1alpha1.PausedAnnotation: "true"}
	createSSHSecret(t, hc)
	create(t, hc)
	got := runHostConfig(t, r, hc.Name)
	c := condition(t, got.Status.Conditions, "Ready")
	if c.Reason != v1alpha1.ReasonPaused || !strings.Contains(c.Message, "not configured yet: a, b") || got.Status.Runs != 0 {
		t.Fatalf("Ready = %s: %s, runs %d", c.Reason, c.Message, got.Status.Runs)
	}

	setPaused(t, got, "")
	got = runHostConfig(t, r, hc.Name)
	if got.Status.Runs != 1 || got.Status.CurrentRun == nil {
		t.Fatalf("resumed: status = %+v", got.Status)
	}
	setPaused(t, got, "true")
	got = runHostConfig(t, r, hc.Name)
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonPaused || got.Status.CurrentRun == nil {
		t.Fatalf("paused during a run: %s: %s", c.Reason, c.Message)
	}
	finishJob(t, "hostconfig-paused-hc-1", "", false)
	got = runHostConfig(t, r, hc.Name)
	if hostStates(got) != "a=Failed b=Failed" || got.Status.CurrentRun != nil || secretExists(t, testNamespace, "hostconfig-paused-hc-1") {
		t.Fatalf("finished while paused: %s, run %v", hostStates(got), got.Status.CurrentRun)
	}

	// The failure stays visible, and isn't tried again before it is resumed.
	now = now.Add(2 * hostRetry)
	got = runHostConfig(t, r, hc.Name)
	if hostStates(got) != "a=Failed b=Failed" || got.Status.Hosts[0].Message == "" || got.Status.Runs != 1 {
		t.Errorf("after the retry time: %s (%q), runs %d", hostStates(got), got.Status.Hosts[0].Message, got.Status.Runs)
	}
	setPaused(t, got, "")
	if got = runHostConfig(t, r, hc.Name); got.Status.Runs != 2 {
		t.Errorf("resumed: runs = %d, want 2", got.Status.Runs)
	}
}
