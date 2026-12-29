package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/event"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func TestVMLabels(t *testing.T) {
	nodePool := validVMNodePool("workers", strings.Repeat("a", 64))
	got := formatLabels(vmLabels(nodePool, v1alpha1.VMStatus{Name: "workers-a", VMID: 112, Node: "pve1"}, vmSize{4, 8192}))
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
	if _, ok := got[rolePrefix+defaultRole]; !ok {
		t.Errorf("the node has no role: %v", got)
	}
	if want := before + 6; len(got) != want {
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

// A node gets the pool's role as soon as it exists, and a new one when the pool's role
// changes. Roles that others gave it stay.
func TestNodeRole(t *testing.T) {
	_, r, node := drainSetup(t, "role")
	r.LabelNodes = true
	r.ResyncPeriod = 10 * time.Minute
	now := time.Now()
	r.Now = func() time.Time { return now }
	node.Labels[rolePrefix+"storage"] = ""
	if err := k8sClient.Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		role *string
		want string
	}{
		{nil, "storage worker"},
		{ptr("gpu"), "gpu storage"},
		{ptr(""), "storage"},
		{ptr("worker"), "storage worker"},
	} {
		np := getNodePool(t, "role")
		np.Spec.Kubernetes = &v1alpha1.KubernetesNode{Role: tc.role}
		if err := k8sClient.Update(context.Background(), &np); err != nil {
			t.Fatal(err)
		}
		mustReconcile(t, r, "role")
		var n corev1.Node
		if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: node.Name}, &n); err != nil {
			t.Fatal(err)
		}
		var roles []string
		for k := range n.Labels {
			if role, ok := strings.CutPrefix(k, rolePrefix); ok {
				roles = append(roles, role)
			}
		}
		slices.Sort(roles)
		if got := strings.Join(roles, " "); got != tc.want {
			t.Errorf("role %v: roles = %q, want %q", ptrValue(tc.role), got, tc.want)
		}
	}
}

// A VM without a node is looked at again in the next pass, not only after the resync period.
func TestNodeRoleAfterJoin(t *testing.T) {
	_, r, node := drainSetup(t, "role-join")
	r.LabelNodes = true
	r.ResyncPeriod = 10 * time.Minute
	if err := k8sClient.Delete(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, r, "role-join")
	create(t, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node.Name, Labels: map[string]string{nodePoolLabel: "role-join"}}})
	mustReconcile(t, r, "role-join")
	var n corev1.Node
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Name: node.Name}, &n); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.Labels[rolePrefix+defaultRole]; !ok {
		t.Errorf("labels = %v, want a role", n.Labels)
	}
}

// The kubelet doesn't start when it's told to give itself a role.
func TestKubeletGetsNoRole(t *testing.T) {
	got := formatLabels(vmLabels(validVMNodePool("workers", "c"), v1alpha1.VMStatus{Name: "a", Node: "pve1"}, vmSize{4, 8192}))
	if strings.Contains(got, rolePrefix) {
		t.Errorf("labels for the kubelet = %s", got)
	}
}

func TestNodeJoined(t *testing.T) {
	hc := func(ready *bool) *v1alpha1.HostConfig {
		return &v1alpha1.HostConfig{Status: v1alpha1.HostConfigStatus{Hosts: []v1alpha1.HostStatus{{Name: "a", NodeReady: ready}}}}
	}
	for _, tc := range []struct {
		before, after *bool
		want          bool
	}{{nil, nil, false}, {nil, ptr(false), false}, {nil, ptr(true), true}, {ptr(false), ptr(true), true}, {ptr(true), ptr(true), false}, {ptr(true), ptr(false), false}} {
		if got := poolCares.Update(event.UpdateEvent{ObjectOld: hc(tc.before), ObjectNew: hc(tc.after)}); got != tc.want {
			t.Errorf("from %v to %v = %v", ptrValue(tc.before), ptrValue(tc.after), got)
		}
	}
}

// A node pool looks again when it gets, loses or shares a HostConfig that joins its VMs, and not
// with every other change of one.
func TestPoolCaresAboutHostConfig(t *testing.T) {
	hc := func(mutate ...func(*v1alpha1.HostConfig)) *v1alpha1.HostConfig {
		c := &v1alpha1.HostConfig{Spec: v1alpha1.HostConfigSpec{VMNodePoolRef: &v1alpha1.VMNodePoolReference{Name: "a"}, KubeadmJoin: &v1alpha1.KubeadmJoin{}}}
		for _, m := range mutate {
			m(c)
		}
		return c
	}
	paused := func(c *v1alpha1.HostConfig) { c.Annotations = map[string]string{v1alpha1.PausedAnnotation: "true"} }
	rerun := func(c *v1alpha1.HostConfig) { c.Annotations = map[string]string{"pvekit.dev/rerun": "1"} }
	noJoin := func(c *v1alpha1.HostConfig) { c.Spec.KubeadmJoin = nil }
	noPool := func(c *v1alpha1.HostConfig) { c.Spec.VMNodePoolRef = nil }
	otherPool := func(c *v1alpha1.HostConfig) { c.Spec.VMNodePoolRef.Name = "b" }
	deleting := func(c *v1alpha1.HostConfig) { c.DeletionTimestamp = ptr(metav1.Now()) }
	for name, tc := range map[string]struct {
		before, after *v1alpha1.HostConfig
		want          bool
	}{
		"created":              {nil, hc(), true},
		"created paused":       {nil, hc(paused), false},
		"created without join": {nil, hc(noJoin), false},
		"created without pool": {nil, hc(noPool), false},
		"paused":               {hc(), hc(paused), true},
		"resumed":              {hc(paused), hc(), true},
		"joins now":            {hc(noJoin), hc(), true},
		"another pool":         {hc(), hc(otherPool), true},
		"no pool any more":     {hc(), hc(noPool), true},
		"being deleted":        {hc(), hc(deleting), true},
		"deleted":              {hc(), nil, true},
		"run again":            {hc(), hc(rerun), false},
		"never had a pool":     {hc(noPool), hc(noPool, rerun), false},
	} {
		var got bool
		switch {
		case tc.before == nil:
			got = poolCares.Create(event.CreateEvent{Object: tc.after})
		case tc.after == nil:
			got = poolCares.Delete(event.DeleteEvent{Object: tc.before})
		default:
			got = poolCares.Update(event.UpdateEvent{ObjectOld: tc.before, ObjectNew: tc.after})
		}
		if got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
