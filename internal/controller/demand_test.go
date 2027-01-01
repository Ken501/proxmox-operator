package controller

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// demandSetup returns a node pool of one VM with 2 cores that may grow to 4 VMs, and whose VM
// has joined as a node with room for one pod of a core.
func demandSetup(t *testing.T, name string, mutate func(*v1alpha1.VMNodePoolSpec)) (*fakeProxmox, *VMNodePoolReconciler) {
	t.Helper()
	pve := newFakeProxmox()
	pve.instantClone = true
	r := newNodePoolReconciler(pve)
	r.ScaleForPods, r.ResyncPeriod = true, 5*time.Minute
	scalingPool(t, pve, name, mutate)
	for range 4 {
		mustReconcile(t, r, name)
	}
	joinNodes(t, name, time.Hour)
	return pve, r
}

func scalingPool(t *testing.T, pve *fakeProxmox, name string, mutate func(*v1alpha1.VMNodePoolSpec)) {
	t.Helper()
	cic := readyConfig(t, pve, name+"-config", nil)
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas = ptr(int32(1))
	np.Spec.Limits = &v1alpha1.Limits{MaxVMs: ptr(int32(4))}
	np.Spec.Scaling = &v1alpha1.Scaling{PendingPods: true}
	if mutate != nil {
		mutate(&np.Spec)
	}
	create(t, np)
	create(t, &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1alpha1.HostConfigSpec{
		VMNodePoolRef: &v1alpha1.VMNodePoolReference{Name: name},
		SSH:           v1alpha1.SSHSpec{User: "me", PrivateKeySecretRef: v1alpha1.SSHKeyReference{Name: "none"}},
		KubeadmJoin:   &v1alpha1.KubeadmJoin{},
	}})
}

// joinNodes creates the Kubernetes nodes of a pool's VMs that have none, Ready since age.
func joinNodes(t *testing.T, name string, age time.Duration) {
	t.Helper()
	np := getNodePool(t, name)
	for _, e := range np.Status.VMs {
		joinNode(t, &np, e, age)
	}
}

// joinNode creates the Kubernetes node of a VM if it has none, Ready since age.
func joinNode(t *testing.T, np *v1alpha1.VMNodePool, e v1alpha1.VMStatus, age time.Duration) {
	t.Helper()
	var there corev1.Node
	if k8sClient.Get(context.Background(), types.NamespacedName{Name: e.Name}, &there) == nil {
		return
	}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: e.Name, Labels: vmLabels(np, e, sizeOf(np, &e))}}
	node.Labels[corev1.LabelHostname] = e.Name
	if k := np.Spec.Kubernetes; k != nil {
		maps.Copy(node.Labels, k.Labels)
	}
	create(t, node)
	node.Spec.Taints = nil // new nodes get not-ready, which a controller removes in a real cluster
	if err := k8sClient.Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	node.Status.Allocatable = corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewQuantity(int64(sizeOf(np, &e).cores), resource.DecimalSI),
		corev1.ResourceMemory: resource.MustParse("1900Mi"), corev1.ResourcePods: resource.MustParse("110"),
	}
	node.Status.Capacity = node.Status.Allocatable
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().Add(-age))}}
	if err := k8sClient.Status().Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
}

func requesting(cpu string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)}
	}
}

// pending creates pods that the scheduler has had no place for since age.
func pending(t *testing.T, prefix string, n int, cpu string, age time.Duration) []*corev1.Pod {
	t.Helper()
	pods := make([]*corev1.Pod, n)
	for i := range n {
		pods[i] = podOn(t, "", fmt.Sprintf("%s-%d", prefix, i), requesting(cpu))
		pods[i].Status.Conditions = []corev1.PodCondition{{
			Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.NewTime(time.Now().Add(-age)),
		}}
		if err := k8sClient.Status().Update(context.Background(), pods[i]); err != nil {
			t.Fatal(err)
		}
	}
	return pods
}

func scaling(t *testing.T, name string) (int32, metav1.Condition) {
	t.Helper()
	np := getNodePool(t, name)
	return np.Status.DesiredReplicas, condition(t, np.Status.Conditions, v1alpha1.ConditionScaling)
}

func removeNow(t *testing.T, pods ...*corev1.Pod) {
	t.Helper()
	for _, pod := range pods {
		if err := k8sClient.Delete(context.Background(), pod, client.GracePeriodSeconds(0)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPendingPodsAddVMs(t *testing.T) {
	const name = "demand"
	pve, r := demandSetup(t, name, nil)
	n, c := scaling(t, name)
	if n != 1 || c.Status != metav1.ConditionTrue {
		t.Fatalf("desiredReplicas = %d, condition = %+v before any pod waits", n, c)
	}
	podOn(t, getNodePool(t, name).Status.VMs[0].Name, "demand-running", requesting("1500m"))

	// Two pods of a core share a VM, so three need two.
	pods := pending(t, "demand", 3, "1", time.Minute)
	mustReconcile(t, r, name)
	if n, c = scaling(t, name); n != 3 || c.Reason != v1alpha1.ReasonActive {
		t.Fatalf("desiredReplicas = %d, condition = %+v; want 3", n, c)
	}
	// The VMs take a while. Neither more checks nor a takeover add any for the same pods.
	for range 4 {
		mustReconcile(t, r, name)
	}
	next := newNodePoolReconciler(pve)
	next.ScaleForPods, next.ResyncPeriod = true, r.ResyncPeriod
	mustReconcile(t, next, name)
	if n, _ = scaling(t, name); n != 3 || len(getNodePool(t, name).Status.VMs) != 3 {
		t.Fatalf("desiredReplicas = %d, %d VMs; want 3 of each", n, len(getNodePool(t, name).Status.VMs))
	}
	// Their nodes have just joined: the scheduler gets a moment.
	joinNodes(t, name, 5*time.Second)
	mustReconcile(t, next, name)
	if n, _ = scaling(t, name); n != 3 {
		t.Fatalf("desiredReplicas = %d right after the nodes joined, want 3", n)
	}

	// Without pods, the VMs stay for now.
	removeNow(t, pods...)
	mustReconcile(t, next, name)
	if n, c = scaling(t, name); n != 3 || c.Message != "no pods are waiting for a VM" {
		t.Errorf("desiredReplicas = %d, condition = %+v without pending pods", n, c)
	}
	// Turned off, the pool goes back to replicas.
	np := getNodePool(t, name)
	np.Spec.Scaling.PendingPods = false
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, next, name)
	np = getNodePool(t, name)
	if active := len(activeVMs(np.Status.VMs)); np.Status.DesiredReplicas != 0 || active != 1 || meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionScaling) != nil {
		t.Errorf("desiredReplicas = %d, %d VMs, conditions = %+v after turning it off", np.Status.DesiredReplicas, active, np.Status.Conditions)
	}
}

func TestPendingPodsWithinLimits(t *testing.T) {
	for name, tt := range map[string]struct {
		limits func(*v1alpha1.Limits)
		want   int32
	}{
		"demand-max":    {func(*v1alpha1.Limits) {}, 4},
		"demand-cores":  {func(l *v1alpha1.Limits) { l.Cores = ptr(int32(5)) }, 2},
		"demand-memory": {func(l *v1alpha1.Limits) { l.Memory = ptr(resource.MustParse("6Gi")) }, 3},
	} {
		t.Run(name, func(t *testing.T) {
			_, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) { tt.limits(s.Limits) })
			removeLater := pending(t, name, 9, "1500m", time.Minute)
			podOn(t, getNodePool(t, name).Status.VMs[0].Name, name+"-running", requesting("1500m"))
			for range 5 {
				mustReconcile(t, r, name)
			}
			n, c := scaling(t, name)
			if n != tt.want || c.Status != metav1.ConditionFalse || c.Reason != v1alpha1.ReasonLimitReached {
				t.Errorf("desiredReplicas = %d, condition = %+v; want %d and LimitReached", n, c, tt.want)
			}
			if vms := len(getNodePool(t, name).Status.VMs); vms != int(tt.want) {
				t.Errorf("%d VMs, want %d", vms, tt.want)
			}
			removeNow(t, removeLater...)
		})
	}
}

// A pod that has room on a node of the pool waits for another reason.
func TestPendingPodsWithRoom(t *testing.T) {
	const name = "demand-room"
	_, r := demandSetup(t, name, nil)
	recorder := events.NewFakeRecorder(100)
	r.Recorder = recorder
	pods := pending(t, name, 1, "1", time.Minute)
	for range 3 {
		mustReconcile(t, r, name)
	}
	n, c := scaling(t, name)
	if n != 1 || !strings.Contains(c.Message, "there is room for it on node") {
		t.Errorf("desiredReplicas = %d, condition = %+v", n, c)
	}
	told := 0
	for len(recorder.Events) > 0 {
		if strings.Contains(<-recorder.Events, "NoVMAdded") {
			told++
		}
	}
	if told != 1 {
		t.Errorf("%d events on the pod in three checks, want 1", told)
	}
	removeNow(t, pods...)
}

func TestPendingPodsSettle(t *testing.T) {
	const name = "demand-young"
	_, r := demandSetup(t, name, nil)
	pods := pending(t, name, 1, "2", 0)
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
	if n, _ := scaling(t, name); err != nil || n != 1 || res.RequeueAfter != podSettle {
		t.Errorf("desiredReplicas = %d, next check in %s, err = %v; want 1 and %s", n, res.RequeueAfter, err, podSettle)
	}
	removeNow(t, pods...)
}

// Each pod goes to the pool with the smallest VMs that it fits on.
func TestPendingPodsChoosePool(t *testing.T) {
	const small, large = "demand-small", "demand-large"
	pve, r := demandSetup(t, large, func(s *v1alpha1.VMNodePoolSpec) { s.Replicas, s.VM.Cores = ptr(int32(0)), 8 })
	scalingPool(t, pve, small, func(s *v1alpha1.VMNodePoolSpec) { s.Replicas = ptr(int32(0)) })
	mustReconcile(t, r, small)
	pods := append(pending(t, "demand-s", 1, "1", time.Minute), pending(t, "demand-l", 1, "6", time.Minute)...)
	for range 2 {
		mustReconcile(t, r, large)
		mustReconcile(t, r, small)
	}
	for _, name := range []string{small, large} {
		if n, c := scaling(t, name); n != 1 {
			t.Errorf("%s: desiredReplicas = %d, condition = %+v; want 1", name, n, c)
		}
	}
	removeNow(t, pods...)
}

func TestPendingPodsNotPossible(t *testing.T) {
	const name = "demand-not"
	_, r := demandSetup(t, name, nil)
	pods := pending(t, name, 1, "2", time.Minute)
	podOn(t, getNodePool(t, name).Status.VMs[0].Name, name+"-running", requesting("1"))

	r.ScaleForPods = false
	mustReconcile(t, r, name)
	if n, c := scaling(t, name); n != 1 || c.Reason != v1alpha1.ReasonNotAllowed {
		t.Errorf("not allowed: desiredReplicas = %d, condition = %+v", n, c)
	}
	r.ScaleForPods = true

	// An error leaves the number alone.
	r.Reader = failingLists{k8sClient}
	mustReconcile(t, r, name)
	if n, c := scaling(t, name); n != 1 || c.Status != metav1.ConditionUnknown || c.Reason != v1alpha1.ReasonReadError {
		t.Errorf("error: desiredReplicas = %d, condition = %+v", n, c)
	}
	r.Reader = k8sClient

	hc := getHostConfig(t, name)
	hc.Annotations = map[string]string{v1alpha1.PausedAnnotation: "true"}
	if err := k8sClient.Update(context.Background(), hc); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, r, name)
	if n, c := scaling(t, name); n != 1 || c.Reason != v1alpha1.ReasonNotJoined {
		t.Errorf("not joined: desiredReplicas = %d, condition = %+v", n, c)
	}
	removeNow(t, pods...)
}

type failingLists struct{ client.Reader }

func (failingLists) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("no answer")
}

// Without any node to copy from, the labels a pod can select come from the pool alone.
func TestPendingPodsFromZero(t *testing.T) {
	const name = "demand-zero"
	_, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) {
		s.Replicas = ptr(int32(0))
		s.Kubernetes = &v1alpha1.KubernetesNode{Labels: map[string]string{"example.com/tier": "batch"}}
	})
	r.LabelNodes = true
	for _, tt := range []struct {
		name     string
		selector map[string]string
		want     int32
		moreThan map[string]string
	}{
		{"other-role", map[string]string{rolePrefix + "gpu": ""}, 0, nil},
		{"unknown", map[string]string{"example.com/tier": "web"}, 0, nil},
		{"proxmox-node", map[string]string{proxmoxNodeLabel: "pve1"}, 0, nil},
		{"role", map[string]string{rolePrefix + defaultRole: ""}, 1, nil},
		{"pool", map[string]string{nodePoolLabel: name}, 1, nil},
		{"own", map[string]string{"example.com/tier": "batch"}, 1, nil},
		{"size", map[string]string{cpuLabel: "2"}, 1, nil},
		{"minimum", nil, 1, map[string]string{cpuLabel: "1", memoryLabel: "1000"}},
		{"minimum-cpu", nil, 0, map[string]string{cpuLabel: "2"}},
		{"minimum-memory", nil, 0, map[string]string{cpuLabel: "1", memoryLabel: "900000"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			np := getNodePool(t, name)
			np.Status.DesiredReplicas = 0
			if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
				t.Fatal(err)
			}
			pod := podOn(t, "", "demand-zero-"+tt.name, func(p *corev1.Pod) {
				requesting("1")(p)
				p.Spec.NodeSelector = tt.selector
				if tt.moreThan == nil {
					return
				}
				var term corev1.NodeSelectorTerm
				for key, n := range tt.moreThan {
					term.MatchExpressions = append(term.MatchExpressions, corev1.NodeSelectorRequirement{Key: key, Operator: corev1.NodeSelectorOpGt, Values: []string{n}})
				}
				p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{term}}}}
			})
			pod.Status.Conditions = []corev1.PodCondition{{
				Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Minute)),
			}}
			if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
				t.Fatal(err)
			}
			defer removeNow(t, pod)
			mustReconcile(t, r, name)
			if n, c := scaling(t, name); n != tt.want {
				t.Fatalf("desiredReplicas = %d, want %d; condition = %+v", n, tt.want, c)
			}
		})
	}
}

// VMs that couldn't be created are no longer wanted when the pods that needed them are gone.
func TestPendingPodsGoneBeforeVMs(t *testing.T) {
	const name = "demand-gone"
	pve, r := demandSetup(t, name, nil)
	now := time.Now()
	r.Now = func() time.Time { return now }
	podOn(t, getNodePool(t, name).Status.VMs[0].Name, name+"-running", requesting("1500m"))
	check := func(when string, want int32) {
		t.Helper()
		// Also by a replica that has just taken over.
		next := newNodePoolReconciler(pve)
		next.ScaleForPods, next.ResyncPeriod, next.Now = true, r.ResyncPeriod, r.Now
		for _, r := range []*VMNodePoolReconciler{r, next} {
			mustReconcile(t, r, name)
			if n, c := scaling(t, name); n != want {
				t.Fatalf("%s: desiredReplicas = %d, want %d; condition = %+v", when, n, want, c)
			}
		}
	}
	pve.cloneErr = errors.New("no space left on device")
	pods := pending(t, name, 3, "1500m", time.Minute)
	check("three pods wait", 4)
	removeNow(t, pods[2])
	check("one pod is gone", 3)
	young := pending(t, name+"-young", 1, "1500m", 0)
	removeNow(t, pods[1])
	check("another is gone, but a new one settles", 3)
	removeNow(t, young...)
	check("the new one is gone too", 2)
	removeNow(t, pods[0])
	check("all are gone", 1)

	pve.cloneErr = nil
	now = now.Add(time.Hour) // past the backoff
	check("Proxmox works again", 1)
	np := getNodePool(t, name)
	if len(np.Status.VMs) != 1 {
		t.Errorf("%d VMs, want 1", len(np.Status.VMs))
	}
	expectReady(t, np, metav1.ConditionTrue, v1alpha1.ReasonReady)
}
