package controller

import (
	"context"
	"errors"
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

// newDrain returns a HostConfig with rollout.drain whose hosts have joined and are Ready.
func newDrain(t *testing.T, name string, hosts int, most string) *rolloutTest {
	t.Helper()
	createClusterInfo(t)
	rt := newRollout(t, name, hosts, func(s *v1alpha1.HostConfigSpec) {
		s.Rollout = &v1alpha1.Rollout{MaxUnavailable: most, Drain: true}
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{}
	})
	rt.r.DrainTimeout, rt.r.PodName = DefaultDrainTimeout, "operator-0"
	var all []string
	for i := range hosts {
		all = append(all, string(rune('0'+i)))
	}
	rt.run(strings.Join(all, ","))
	rt.finish("")
	rt.run("")
	for i := range hosts {
		rt.node(i, corev1.ConditionTrue)
	}
	rt.now = rt.now.Add(rolloutSettle)
	rt.run("")
	return rt
}

// cordoned wants these nodes to be cordoned, by their numbers, and no others.
func (rt *rolloutTest) cordoned(want string) {
	rt.t.Helper()
	var nodes corev1.NodeList
	if err := k8sClient.List(context.Background(), &nodes); err != nil {
		rt.t.Fatal(err)
	}
	var got []string
	for _, n := range nodes.Items {
		if number, ok := strings.CutPrefix(n.Name, rt.name+"-"); ok && n.Spec.Unschedulable {
			got = append(got, number)
		}
	}
	if s := strings.Join(got, ","); s != want {
		rt.t.Fatalf("cordoned nodes: %q, want %q", s, want)
	}
}

func (rt *rolloutTest) editNode(name string, mutate func(*corev1.Node)) {
	rt.t.Helper()
	var node corev1.Node
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: name}, &node); err != nil {
		rt.t.Fatal(err)
	}
	mutate(&node)
	if err := k8sClient.Update(context.Background(), &node); err != nil {
		rt.t.Fatal(err)
	}
}

func podGone(t *testing.T, pod *corev1.Pod) bool {
	t.Helper()
	var p corev1.Pod
	err := k8sClient.Get(context.Background(), client.ObjectKeyFromObject(pod), &p)
	if client.IgnoreNotFound(err) != nil {
		t.Fatal(err)
	}
	return apierrors.IsNotFound(err) || p.DeletionTimestamp != nil
}

// removePod ends a pod for good: there is no kubelet in these tests.
func removePod(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	if err := k8sClient.Delete(context.Background(), pod, client.GracePeriodSeconds(0)); client.IgnoreNotFound(err) != nil {
		t.Fatal(err)
	}
}

// A pod that came back to the cordoned node stays there, and the run starts all the same.
func TestHostDrainPodCameBack(t *testing.T) {
	rt := newDrain(t, "hdback", 2, "1")
	rt.now = time.Now().Add(-time.Hour) // the pods are created in real time
	tolerant := func(p *corev1.Pod) { p.Spec.Tolerations = everything }
	web := podOn(t, "hdback-0", "hdback-web", nil)
	rt.change("two")
	rt.run("")
	rt.cordoned("0")
	if !podGone(t, web) {
		t.Fatal("the pod wasn't evicted")
	}
	back := podOn(t, "hdback-0", "hdback-back", tolerant)
	rt.run("")
	removePod(t, web)
	rt.run("0")
	if podGone(t, back) {
		t.Error("the pod that came back was evicted")
	}
}

func TestHostDrain(t *testing.T) {
	rt := newDrain(t, "hd", 3, "1")
	web := podOn(t, "hd-0", "hd-web", nil)
	self := podOn(t, "hd-0", "operator-0", func(p *corev1.Pod) { p.Namespace = testNamespace })
	other := podOn(t, "hd-1", "hd-other", nil)

	rt.change("two")
	hc := rt.run("")
	rt.cordoned("0")
	if !podGone(t, web) || podGone(t, self) || podGone(t, other) {
		t.Fatal("want only the pod on the first node to be evicted, and never the operator's own")
	}
	if hc.Status.Hosts[0].DrainStartedAt == nil || hc.Status.Hosts[1].DrainStartedAt != nil {
		t.Fatalf("hosts = %+v", hc.Status.Hosts)
	}
	removePod(t, web)
	rt.run("0")
	rt.finish("")

	// Its node stays cordoned until it has been back for a while, and the next one waits for it
	hc = rt.run("")
	rt.cordoned("0")
	if c := condition(t, hc.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonRollingOut {
		t.Fatalf("condition = %+v", c)
	}
	rt.now = rt.now.Add(rolloutSettle)
	rt.node(0, corev1.ConditionFalse)
	rt.run("")
	rt.cordoned("0")
	rt.node(0, corev1.ConditionTrue)
	removePod(t, other)
	rt.run("1") // nothing runs on it, so the run starts at once
	rt.cordoned("1")
	rt.finish("")
	rt.run("")
	rt.now = rt.now.Add(rolloutSettle)
	rt.run("2")
	rt.finish("")
	hc = rt.run("")
	rt.cordoned("2")
	if c := condition(t, hc.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonRollingOut || !strings.Contains(c.Message, "hd-2") {
		t.Fatalf("condition = %+v", c)
	}
	rt.now = rt.now.Add(rolloutSettle)
	hc = rt.run("")
	rt.cordoned("")
	if c := condition(t, hc.Status.Conditions, "Ready"); c.Status != metav1.ConditionTrue || hc.Status.Hosts[2].DrainStartedAt != nil {
		t.Fatalf("condition = %+v, hosts = %+v", c, hc.Status.Hosts)
	}
}

func TestHostDrainTogether(t *testing.T) {
	rt := newDrain(t, "hdt", 3, "2")
	pod := podOn(t, "hdt-1", "hdt-pod", nil)
	rt.change("two")
	hc := rt.run("") // 0 is empty, but gets its run together with 1
	rt.cordoned("0,1")
	for _, h := range hc.Status.Hosts {
		if !strings.Contains(h.Message, "draining node hdt-1: 1 pods left") {
			t.Errorf("message of %s = %q", h.Name, h.Message)
		}
	}
	removePod(t, pod)
	rt.run("0,1")
}

func TestHostDrainBudgetAndTimeout(t *testing.T) {
	rt := newDrain(t, "hdb", 1, "1")
	pod := podOn(t, "hdb-0", "hdb-pod", nil)
	one := intstr.FromInt32(1)
	pdb := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "hdb"}, Spec: policyv1.PodDisruptionBudgetSpec{
		MinAvailable: &one, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "hdb-pod"}},
	}}
	create(t, pdb)
	pdb.Status.ObservedGeneration = pdb.Generation
	if err := k8sClient.Status().Update(context.Background(), pdb); err != nil {
		t.Fatal(err)
	}
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	rt.change("two")
	hc := rt.run("")
	if m := hc.Status.Hosts[0].Message; !strings.Contains(m, "a PodDisruptionBudget holds default/hdb-pod") {
		t.Fatalf("message = %q", m)
	}
	rt.now = rt.now.Add(DefaultDrainTimeout + time.Second)
	rt.run("0")
	if podGone(t, pod) {
		t.Error("the pod was deleted in spite of its budget")
	}
	rt.cordoned("0")
}

// A pod that can't be evicted doesn't hold a host for longer than the timeout.
func TestHostDrainError(t *testing.T) {
	rt := newDrain(t, "hde", 1, "1")
	stuck := podOn(t, "hde-0", "hde-a", nil)
	twoBudgets(t, stuck)
	other := podOn(t, "hde-0", "hde-b", nil)
	rt.change("two")
	hc := rt.run("")
	if m := hc.Status.Hosts[0].Message; !strings.Contains(m, "evicting pod default/hde-a") {
		t.Fatalf("message = %q", m)
	}
	if !podGone(t, other) {
		t.Error("the other pod wasn't evicted")
	}
	rt.now = rt.now.Add(DefaultDrainTimeout + time.Second)
	rt.run("0")
	if podGone(t, stuck) {
		t.Error("the pod was deleted in spite of its budgets")
	}
	rt.cordoned("0")
}

func TestHostDrainFailedRun(t *testing.T) {
	rt := newDrain(t, "hdf", 2, "1")
	rt.change("broken")
	rt.run("0")
	rt.finish("0")
	rt.run("")
	rt.now = rt.now.Add(rolloutSettle)
	rt.run("")
	rt.cordoned("0") // whoever looks into it finds it without pods, and the next host isn't touched
	rt.change("repaired")
	rt.run("0")
	rt.finish("")
	rt.run("")
	rt.now = rt.now.Add(rolloutSettle)
	rt.run("1")
	rt.cordoned("1")
}

func TestHostDrainLeavesCordons(t *testing.T) {
	rt := newDrain(t, "hdc", 1, "1")
	rt.editNode("hdc-0", func(n *corev1.Node) { n.Spec.Unschedulable = true })
	rt.change("two")
	rt.run("0")
	rt.finish("")
	rt.run("")
	rt.now = rt.now.Add(rolloutSettle)
	rt.run("")
	rt.cordoned("0") // somebody cordoned it before
}

func TestHostDrainStops(t *testing.T) {
	ctx := context.Background()
	for name, stop := range map[string]func(*v1alpha1.HostConfig){
		"taken-back": func(hc *v1alpha1.HostConfig) { hc.Spec.Playbooks[0].Inline = "- hosts: all\n  tasks: []\n" },
		"host-gone":  func(hc *v1alpha1.HostConfig) { hc.Spec.Hosts = hc.Spec.Hosts[1:] },
		"no-drain":   func(hc *v1alpha1.HostConfig) { hc.Spec.Rollout.Drain = false },
	} {
		t.Run(name, func(t *testing.T) {
			rt := newDrain(t, "hds-"+name, 2, "1")
			podOn(t, rt.name+"-0", rt.name, nil)
			podOn(t, rt.name+"-1", rt.name+"-1", nil)
			rt.change("two")
			rt.run("")
			rt.cordoned("0")
			hc := getHostConfig(t, rt.name)
			stop(hc)
			if err := k8sClient.Update(ctx, hc); err != nil {
				t.Fatal(err)
			}
			hc = runHostConfig(t, rt.r, rt.name)
			rt.cordoned(map[string]string{"host-gone": "1"}[name]) // the next one's turn
			if name != "host-gone" && hc.Status.Hosts[0].DrainStartedAt != nil {
				t.Errorf("hosts = %+v", hc.Status.Hosts)
			}
		})
	}
	t.Run("deleted", func(t *testing.T) {
		rt := newDrain(t, "hds-deleted", 1, "1")
		podOn(t, "hds-deleted-0", "hds-deleted", nil)
		rt.change("two")
		rt.run("")
		rt.cordoned("0")
		if err := rt.r.reopenOrphans(ctx); err != nil {
			t.Fatal(err)
		}
		rt.cordoned("0") // it's still there
		old := getHostConfig(t, rt.name)
		if err := k8sClient.Delete(ctx, getHostConfig(t, rt.name)); err != nil {
			t.Fatal(err)
		}
		if err := reconcileOnce(t, rt.r, rt.name); err != nil {
			t.Fatal(err)
		}
		rt.cordoned("")

		// The same, but another one with its name is there before the operator looks
		rt.editNode("hds-deleted-0", func(n *corev1.Node) {
			n.Spec.Unschedulable = true
			metav1.SetMetaDataAnnotation(&n.ObjectMeta, drainedForAnnotation, drainMark(old))
		})
		again := &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: rt.name}, Spec: old.Spec}
		create(t, again)
		// It looks again when the API server gave no answer the first time
		reader := rt.r.Reader
		rt.r.Reader = flakyClient{k8sClient, func(what string, obj any) (before, after error) {
			if _, ok := obj.(*corev1.NodeList); ok {
				return errors.New("no answer"), nil
			}
			return nil, nil
		}}
		if err := reconcileOnce(t, rt.r, rt.name); err == nil {
			t.Fatal("no error although the nodes couldn't be listed")
		}
		rt.r.Reader = reader
		rt.cordoned("0")
		if c := condition(t, getHostConfig(t, rt.name).Status.Conditions, v1alpha1.ConditionReady); c.Reason != v1alpha1.ReasonRunError {
			t.Errorf("Ready = %s: %s", c.Reason, c.Message)
		}
		if err := reconcileOnce(t, rt.r, rt.name); err != nil {
			t.Fatal(err)
		}
		rt.cordoned("")
	})
}

// A node that is being drained isn't given up for one that comes earlier in the list.
func TestHostDrainGoesOn(t *testing.T) {
	rt := newDrain(t, "hdg", 2, "1")
	rt.editNode("hdg-0", func(n *corev1.Node) {
		metav1.SetMetaDataAnnotation(&n.ObjectMeta, v1alpha1.DoNotDisruptAnnotation, "true")
	})
	pod := podOn(t, "hdg-1", "hdg-pod", nil)
	rt.change("two")
	rt.run("")
	rt.cordoned("1")
	rt.editNode("hdg-0", func(n *corev1.Node) { delete(n.Annotations, v1alpha1.DoNotDisruptAnnotation) })
	rt.run("")
	rt.cordoned("1")
	removePod(t, pod)
	rt.run("1")
}

func TestHostDrainKeepsProtected(t *testing.T) {
	rt := newDrain(t, "hdp", 3, "1")
	pod := podOn(t, "hdp-0", "hdp-pod", func(p *corev1.Pod) { p.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"} })
	rt.editNode("hdp-1", func(n *corev1.Node) {
		metav1.SetMetaDataAnnotation(&n.ObjectMeta, removingAnnotation, rt.now.UTC().Format(time.RFC3339))
	})
	rt.change("two")
	hc := rt.run("2")
	rt.cordoned("2")
	if m := hc.Status.Hosts[0].Message; !strings.Contains(m, "pod default/hdp-pod has the annotation") {
		t.Errorf("message = %q", m)
	}
	if m := hc.Status.Hosts[1].Message; !strings.Contains(m, "about to be removed") {
		t.Errorf("message = %q", m)
	}
	rt.finish("")
	rt.run("")
	rt.now = rt.now.Add(rolloutSettle)
	rt.run("")
	rt.cordoned("")
	if podGone(t, pod) {
		t.Error("the protected pod was evicted")
	}
}

// A VM that is deleted while its node is drained for a HostConfig keeps its node cordoned.
func TestHostDrainTakenOver(t *testing.T) {
	_, r, node := drainSetup(t, "hdo")
	base := node.DeepCopy()
	node.Spec.Unschedulable = true
	metav1.SetMetaDataAnnotation(&node.ObjectMeta, drainedForAnnotation, "gone/1")
	if err := k8sClient.Patch(context.Background(), node, client.MergeFrom(base)); err != nil {
		t.Fatal(err)
	}
	podOn(t, node.Name, "hdo-pod", nil)
	scaleTo(t, "hdo", 0)
	mustReconcile(t, r, "hdo")
	mustReconcile(t, r, "hdo")
	h := hostConfigReconciler()
	h.DrainTimeout = DefaultDrainTimeout
	if err := h.reopenOrphans(context.Background()); err != nil {
		t.Fatal(err)
	}
	var now corev1.Node
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: node.Name}, &now); err != nil {
		t.Fatal(err)
	}
	if !now.Spec.Unschedulable || now.Annotations[drainedForAnnotation] != "" {
		t.Errorf("node = %+v, annotations %v", now.Spec, now.Annotations)
	}
}

func TestHostDrainNotPossible(t *testing.T) {
	hc := newHostConfig("hdn-no-join", func(s *v1alpha1.HostConfigSpec) { s.Rollout = &v1alpha1.Rollout{Drain: true} })
	if err := k8sClient.Create(context.Background(), hc); err == nil || !strings.Contains(err.Error(), "rollout.drain needs") {
		t.Errorf("without a join: %v", err)
	}
	createClusterInfo(t)
	rt := newRollout(t, "hdn", 1, func(s *v1alpha1.HostConfigSpec) {
		s.Rollout = &v1alpha1.Rollout{Drain: true}
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{}
	})
	if c := condition(t, rt.run("").Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonInvalidSpec || !strings.Contains(c.Message, "drainNodes") {
		t.Errorf("condition = %+v", c)
	}
}
