package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// drainSetup returns a node pool with one Ready VM and the VM's Ready Kubernetes node.
func drainSetup(t *testing.T, name string) (*fakeProxmox, *VMNodePoolReconciler, *corev1.Node) {
	t.Helper()
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	r.Reader, r.DrainTimeout = k8sClient, DefaultDrainTimeout
	cic := readyConfig(t, pve, name+"-config", nil)
	nodePool := validVMNodePool(name, cic.Name)
	nodePool.Spec.Replicas = ptr(int32(1))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, name)
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{
		Name:   getNodePool(t, name).Status.VMs[0].Name,
		Labels: map[string]string{nodePoolLabel: name},
	}}
	create(t, node)
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if err := k8sClient.Status().Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	return pve, r, node
}

func podOn(t *testing.T, node, name string, mutate func(*corev1.Pod)) *corev1.Pod {
	t.Helper()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: map[string]string{"app": name}},
		Spec:       corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Image: "x"}}},
	}
	if mutate != nil {
		mutate(pod)
	}
	create(t, pod)
	return pod
}

func scaleTo(t *testing.T, name string, n int32) {
	t.Helper()
	np := getNodePool(t, name)
	np.Spec.Replicas = ptr(n)
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
}

func nodeGone(t *testing.T, name string) bool {
	t.Helper()
	err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &corev1.Node{})
	if client.IgnoreNotFound(err) != nil {
		t.Fatal(err)
	}
	return apierrors.IsNotFound(err)
}

func TestDrain(t *testing.T) {
	ctx := context.Background()
	pve, r, node := drainSetup(t, "drain")
	app := podOn(t, node.Name, "drain-app", nil)
	guarded := podOn(t, node.Name, "drain-guarded", nil)
	daemon := podOn(t, node.Name, "drain-daemon", func(p *corev1.Pod) {
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "d", UID: "1", Controller: ptr(true)}}
	})
	guarded.Status.Phase = corev1.PodRunning // the budget ignores Pending pods
	if err := k8sClient.Status().Update(ctx, guarded); err != nil {
		t.Fatal(err)
	}
	// Without its controller, a PodDisruptionBudget allows no disruption.
	pdb := &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "drain-guarded"},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable: ptr(intstr.FromInt32(1)),
			Selector:     &metav1.LabelSelector{MatchLabels: guarded.Labels},
		},
	}
	create(t, pdb)

	scaleTo(t, "drain", 0)
	mustReconcile(t, r, "drain")
	vm := getNodePool(t, "drain").Status.VMs[0]
	if !strings.Contains(vm.Message, "2 pods left") || !strings.Contains(vm.Message, "holds default/drain-guarded") {
		t.Errorf("message = %q", vm.Message)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(node), node); err != nil || !node.Spec.Unschedulable {
		t.Errorf("node cordoned = %v (%v)", node.Spec.Unschedulable, err)
	}
	if n := pve.count("Power"); n != 1 {
		t.Fatalf("the VM was powered off while pods are left (%d power changes)", n)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(app), app); err != nil || app.DeletionTimestamp == nil {
		t.Errorf("app wasn't evicted: %v", err)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(daemon), daemon); err != nil || daemon.DeletionTimestamp != nil {
		t.Errorf("the DaemonSet's pod was evicted: %v", err)
	}

	// The pods leave: the VM and its node go.
	for _, p := range []*corev1.Pod{app, guarded} {
		if err := k8sClient.Delete(ctx, p, client.GracePeriodSeconds(0)); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		mustReconcile(t, r, "drain")
	}
	if np := getNodePool(t, "drain"); len(np.Status.VMs) != 0 || !nodeGone(t, node.Name) {
		t.Errorf("VMs = %+v, node gone = %v", np.Status.VMs, nodeGone(t, node.Name))
	}
}

func TestDrainTimeout(t *testing.T) {
	_, r, node := drainSetup(t, "drain-timeout")
	podOn(t, node.Name, "drain-timeout-app", nil) // no kubelet: it never leaves
	scaleTo(t, "drain-timeout", 0)
	mustReconcile(t, r, "drain-timeout")
	if n := len(getNodePool(t, "drain-timeout").Status.VMs); n != 1 {
		t.Fatalf("%d VMs while draining, want 1", n)
	}
	r.Now = func() time.Time { return time.Now().Add(DefaultDrainTimeout + time.Minute) }
	for range 3 {
		mustReconcile(t, r, "drain-timeout")
	}
	if np := getNodePool(t, "drain-timeout"); len(np.Status.VMs) != 0 || !nodeGone(t, node.Name) {
		t.Errorf("VMs = %+v after the timeout, node gone = %v", np.Status.VMs, nodeGone(t, node.Name))
	}
}

// Another machine's node with the VM's name is left alone, and so are all nodes when
// draining is off.
func TestDrainLeavesOtherNodes(t *testing.T) {
	for _, tc := range []struct {
		name, label string
		timeout     time.Duration
	}{
		{"drain-foreign", "", DefaultDrainTimeout},
		{"drain-off", "drain-off", 0},
	} {
		_, r, node := drainSetup(t, tc.name)
		r.DrainTimeout = tc.timeout
		node.Labels = map[string]string{nodePoolLabel: tc.label}
		if err := k8sClient.Update(context.Background(), node); err != nil {
			t.Fatal(err)
		}
		podOn(t, node.Name, tc.name, nil)
		scaleTo(t, tc.name, 0)
		for range 3 {
			mustReconcile(t, r, tc.name)
		}
		if err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(node), node); err != nil || node.Spec.Unschedulable {
			t.Errorf("%s: node changed: unschedulable %v, %v", tc.name, node.Spec.Unschedulable, err)
		}
		if n := len(getNodePool(t, tc.name).Status.VMs); n != 0 {
			t.Errorf("%s: %d VMs left", tc.name, n)
		}
	}
}

// The node of a VM someone deleted in Proxmox goes too.
func TestNodeOfDisappearedVM(t *testing.T) {
	pve, r, node := drainSetup(t, "drain-gone")
	for id, v := range pve.vms {
		if v.pool == testPool && !v.template {
			delete(pve.vms, id)
		}
	}
	mustReconcile(t, r, "drain-gone")
	if !nodeGone(t, node.Name) {
		t.Error("the node is still there")
	}
}

// Scaling down removes nodes with DoNotDisruptAnnotation last, but does remove them.
func TestScaleDownKeepsProtectedNodes(t *testing.T) {
	ctx := context.Background()
	const name = "protect"
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	r.MaxNewVMs, r.Reader = 5, k8sClient
	cic := readyConfig(t, pve, name+"-config", nil)
	nodePool := validVMNodePool(name, cic.Name)
	nodePool.Spec.Replicas = ptr(int32(5))
	create(t, nodePool)
	for range 4 {
		mustReconcile(t, r, name)
	}
	r.DrainTimeout = DefaultDrainTimeout
	np := getNodePool(t, name)
	protect := map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"}
	for i := range np.Status.VMs {
		e := &np.Status.VMs[i]
		// The last ones are the newest, which go first otherwise.
		e.CreatedAt = &metav1.Time{Time: time.Now().Add(time.Duration(i-10) * time.Minute)}
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: e.Name, Labels: map[string]string{nodePoolLabel: name}}}
		if i == 4 {
			node.Annotations = protect
		}
		create(t, node)
	}
	if err := k8sClient.Status().Update(ctx, &np); err != nil {
		t.Fatal(err)
	}
	vms := np.Status.VMs
	podOn(t, vms[3].Name, "protect-app", func(p *corev1.Pod) { p.Annotations = protect })
	podOn(t, vms[2].Name, "protect-daemon", func(p *corev1.Pod) {
		p.Annotations = protect
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "DaemonSet", Name: "d", UID: "1", Controller: ptr(true)}}
	})
	podOn(t, vms[1].Name, "protect-not", func(p *corev1.Pod) { p.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "false"} })

	// Without knowing which nodes to keep, nothing is deleted.
	drainEvents(r)
	scaleTo(t, name, 2)
	r.Reader = failingReader{k8sClient}
	if err := reconcileOnce(t, r, name); err == nil || !strings.Contains(err.Error(), "nodes to keep") {
		t.Errorf("reconcile = %v, want an error about the nodes to keep", err)
	}
	if n := len(ownedVMs(pve)); n != 5 {
		t.Fatalf("%d VMs, want all 5", n)
	}
	r.Reader = k8sClient

	names := func() (out []string) {
		for _, e := range getNodePool(t, name).Status.VMs {
			if e.Phase != v1alpha1.VMPhaseDeleting {
				out = append(out, e.Name)
			}
		}
		return out
	}
	for range 3 {
		mustReconcile(t, r, name)
	}
	if got := names(); len(got) != 2 || got[0] != vms[3].Name || got[1] != vms[4].Name {
		t.Errorf("left: %v, want the protected %s and %s", got, vms[3].Name, vms[4].Name)
	}
	if ev := drainEvents(r); strings.Contains(ev, "in spite of") {
		t.Errorf("events = %s", ev)
	}
	scaleTo(t, name, 1)
	mustReconcile(t, r, name)
	if got := names(); len(got) != 1 {
		t.Errorf("left: %v, want one", got)
	}
	if ev := drainEvents(r); !strings.Contains(ev, "in spite of "+v1alpha1.DoNotDisruptAnnotation) {
		t.Errorf("events = %s", ev)
	}
}

// failingReader can't list pods.
type failingReader struct{ client.Reader }

func (failingReader) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errProxmoxDown
}

// A PodDisruptionBudget that Kubernetes hasn't looked at yet must not stop the operator: the API
// server then asks to come back later, and the client would wait for that by itself.
func TestDrainWithNewPodDisruptionBudget(t *testing.T) {
	const name = "drain-new-pdb"
	_, r, node := drainSetup(t, name)
	pod := podOn(t, node.Name, name, nil)
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	create(t, &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
		Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}}},
	})
	scaleTo(t, name, 0)
	start := time.Now()
	mustReconcile(t, r, name)
	if took := time.Since(start); took > 2*evictWait {
		t.Errorf("one check took %s", took)
	}
	np := getNodePool(t, name)
	if len(np.Status.VMs) != 1 || !strings.Contains(np.Status.VMs[0].Message, "a PodDisruptionBudget holds default/"+name) {
		t.Errorf("VMs = %+v, want one that waits for the budget", np.Status.VMs)
	}
}

// twoBudgets makes a pod one that Kubernetes never evicts: it answers with an error when a pod has
// more than one PodDisruptionBudget.
func twoBudgets(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	pod.Status.Phase = corev1.PodRunning // the budgets ignore Pending pods
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-one", "-two"} {
		create(t, &policyv1.PodDisruptionBudget{
			ObjectMeta: metav1.ObjectMeta{Namespace: pod.Namespace, Name: pod.Name + suffix},
			Spec:       policyv1.PodDisruptionBudgetSpec{Selector: &metav1.LabelSelector{MatchLabels: pod.Labels}},
		})
	}
}

// everything is how a pod tolerates every taint, also that of a cordoned node.
var everything = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}

// A pod that the scheduler put on the cordoned node again isn't evicted once more. Others are.
func TestDrainLeavesPodThatCameBack(t *testing.T) {
	const name = "drain-back"
	_, r, node := drainSetup(t, name)
	r.Now = func() time.Time { return time.Now().Add(-5 * time.Minute) } // the pods are created in real time
	tolerant := func(p *corev1.Pod) { p.Spec.Tolerations = everything }
	first := podOn(t, node.Name, name+"-a", tolerant)
	other := podOn(t, node.Name, name+"-b", nil)
	scaleTo(t, name, 0)
	r.Now = time.Now
	first.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
	if cameBack(first, time.Now()) {
		t.Error("a pod from before counts as one that came back")
	}
	start := time.Now().Add(3 * time.Second).Truncate(time.Second)
	r.Now = func() time.Time { return start }
	mustReconcile(t, r, name)
	if !podGone(t, first) || !podGone(t, other) {
		t.Fatal("not all pods were evicted")
	}
	removePod(t, first)
	removePod(t, other)
	time.Sleep(time.Until(start.Add(time.Second)))
	back := podOn(t, node.Name, name+"-c", tolerant)
	stray := podOn(t, node.Name, name+"-d", nil)
	r.Now = func() time.Time { return start.Add(10 * time.Second) }
	mustReconcile(t, r, name)
	if podGone(t, back) || !podGone(t, stray) {
		t.Errorf("evicted: the pod that came back %v, the other %v; want false, true", podGone(t, back), podGone(t, stray))
	}
	removePod(t, stray)
	for range 5 {
		mustReconcile(t, r, name)
	}
	if n := len(getNodePool(t, name).Status.VMs); n != 0 {
		t.Errorf("%d VMs left: %+v", n, getNodePool(t, name).Status.VMs)
	}
}

func TestIgnoresCordon(t *testing.T) {
	for name, tt := range map[string]struct {
		tolerations []corev1.Toleration
		want        bool
	}{
		"none":     {nil, false},
		"all":      {everything, true},
		"cordon":   {[]corev1.Toleration{{Key: corev1.TaintNodeUnschedulable, Operator: corev1.TolerationOpExists}}, true},
		"effect":   {[]corev1.Toleration{{Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute}}, false},
		"another":  {[]corev1.Toleration{{Key: "example.com/gpu", Operator: corev1.TolerationOpExists}}, false},
		"schedule": {[]corev1.Toleration{{Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}, true},
	} {
		if got := ignoresCordon(&corev1.Pod{Spec: corev1.PodSpec{Tolerations: tt.tolerations}}); got != tt.want {
			t.Errorf("%s: %v, want %v", name, got, tt.want)
		}
	}
}

// A pod that can't be evicted doesn't keep the others from leaving in time.
func TestDrainGoesOnAfterError(t *testing.T) {
	const name = "drain-error"
	_, r, node := drainSetup(t, name)
	stuck := podOn(t, node.Name, name+"-a", nil) // the first in the list
	twoBudgets(t, stuck)
	others := []*corev1.Pod{podOn(t, node.Name, name+"-b", nil), podOn(t, node.Name, name+"-c", nil)}
	scaleTo(t, name, 0)
	if err := reconcileOnce(t, r, name); err == nil || !strings.Contains(err.Error(), "evicting pod default/"+stuck.Name) {
		t.Errorf("error = %v, want one about %s", err, stuck.Name)
	}
	for _, pod := range others {
		if !podGone(t, pod) {
			t.Errorf("%s wasn't evicted", pod.Name)
		}
	}
	if podGone(t, stuck) {
		t.Errorf("%s was deleted in spite of its budgets", stuck.Name)
	}
}
