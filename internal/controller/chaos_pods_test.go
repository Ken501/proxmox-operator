package controller

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// chaosPods plays the parts of Kubernetes that a node pool that scales with the pods meets: VMs join
// as nodes, the scheduler places pods, and pods whose node is gone are created again.
type chaosPods struct {
	t        *testing.T
	pool     string
	running  func(vm string) bool
	now      func() time.Time
	cpu      map[string]string // app → what its pod requests
	made     int
	note     func(string, ...any)
	cordoned map[string]bool
	joined   func(vm string) bool // nil: every VM that is Ready joins
	version  string               // of Kubernetes, which new nodes get
	kubelets map[string]string    // VM and when it was created, and its version, also when its node comes back
	spread   int32                // the pods must be spread evenly, over at least this many nodes; 0 turns it off
}

func (c *chaosPods) add(app, cpu string) {
	c.cpu[app] = cpu
	c.create(app)
}

func (c *chaosPods) create(app string) {
	c.made++
	waitingPod(c.t, fmt.Sprintf("%s-%d", app, c.made), c.pool, c.now(), func(p *corev1.Pod) {
		requesting(c.cpu[app])(p)
		p.Labels = map[string]string{"app": app, "chaos": c.pool}
		if c.spread > 0 {
			p.Spec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{
				MaxSkew: 1, MinDomains: &c.spread, TopologyKey: corev1.LabelHostname, WhenUnsatisfiable: corev1.DoNotSchedule,
				LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"chaos": c.pool}},
			}}
		}
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: app, UID: "1", Controller: ptr(true)}}
	})
}

func (c *chaosPods) remove(app string) {
	delete(c.cpu, app)
	for _, p := range c.pods() {
		if p.Labels["app"] == app {
			removeNow(c.t, &p)
		}
	}
}

func (c *chaosPods) pods() []corev1.Pod {
	c.t.Helper()
	var list corev1.PodList
	if err := k8sClient.List(context.Background(), &list, client.MatchingLabels{"chaos": c.pool}); err != nil {
		c.t.Fatal(err)
	}
	return list.Items
}

func (c *chaosPods) nodes() []corev1.Node {
	c.t.Helper()
	var list corev1.NodeList
	if err := k8sClient.List(context.Background(), &list, client.MatchingLabels{nodePoolLabel: c.pool}); err != nil {
		c.t.Fatal(err)
	}
	return list.Items
}

// forget deletes the node of a VM that the operator can't know of.
func (c *chaosPods) forget(vm string) {
	for _, n := range c.nodes() {
		if n.Name == vm {
			if err := k8sClient.Delete(context.Background(), &n); err != nil {
				c.t.Fatal(err)
			}
		}
	}
}

// tick lets Kubernetes react to what happened.
func (c *chaosPods) tick() {
	c.t.Helper()
	np := getNodePool(c.t, c.pool)
	for _, e := range np.Status.VMs {
		if e.Phase == v1alpha1.VMPhaseReady && c.running(e.Name) && (c.joined == nil || c.joined(e.Name)) {
			joinNode(c.t, &np, e, time.Hour)
			c.installed(e)
		}
	}
	free := map[string]int64{} // node → its free millicores
	on := map[string]int{}     // node → its pods, also when it takes no more
	for _, n := range c.nodes() {
		on[n.Name] = 0
		if n.Spec.Unschedulable != c.cordoned[n.Name] {
			c.cordoned[n.Name] = n.Spec.Unschedulable
			c.note("node %s is cordoned: %v", n.Name, n.Spec.Unschedulable)
		}
		up := c.running(n.Name)
		if up != isNodeReady(&n) {
			nodeReadyIs(c.t, n.Name, map[bool]corev1.ConditionStatus{true: corev1.ConditionTrue, false: corev1.ConditionUnknown}[up])
		}
		if up {
			free[n.Name] = n.Status.Allocatable.Cpu().MilliValue()
			if n.Spec.Unschedulable || n.DeletionTimestamp != nil {
				free[n.Name] = -1 << 40
			}
		}
	}
	var waits []corev1.Pod
	for _, p := range c.pods() {
		_, up := free[p.Spec.NodeName]
		switch {
		case p.Spec.NodeName == "":
			waits = append(waits, p)
		case !up || p.DeletionTimestamp != nil:
			removeNow(c.t, &p)
			c.create(p.Labels["app"])
		default:
			free[p.Spec.NodeName] -= p.Spec.Containers[0].Resources.Requests.Cpu().MilliValue()
			on[p.Spec.NodeName]++
		}
	}
	for _, p := range waits {
		need := p.Spec.Containers[0].Resources.Requests.Cpu().MilliValue()
		for node, left := range free {
			fewest := slices.Min(slices.Collect(maps.Values(on)))
			if len(on) < int(c.spread) {
				fewest = 0
			}
			if left < need || c.spread > 0 && on[node] > fewest {
				continue
			}
			if err := k8sClient.SubResource("binding").Create(context.Background(), &p, &corev1.Binding{Target: corev1.ObjectReference{Kind: "Node", Name: node}}); err != nil {
				c.t.Fatal(err)
			}
			free[node] -= need
			on[node]++
			break
		}
	}
}

// installed tells the version of a VM's kubelet, which stays what it was when the VM joined first.
func (c *chaosPods) installed(e v1alpha1.VMStatus) {
	if c.version == "" {
		return
	}
	id := e.Name + "@" + e.CreatedAt.String()
	if c.kubelets[id] == "" {
		c.kubelets[id] = c.version
	}
	for _, n := range c.nodes() {
		if n.Name == e.Name && n.Status.NodeInfo.KubeletVersion == "" {
			n.Status.NodeInfo.KubeletVersion = "v" + c.kubelets[id]
			if err := k8sClient.Status().Update(context.Background(), &n); err != nil {
				c.t.Fatal(err)
			}
		}
	}
}

// wrong says what isn't as it should be once everything has settled: every pod runs, and every node
// is needed.
func (c *chaosPods) wrong(vms []v1alpha1.VMStatus) string {
	used := map[string]bool{}
	for _, p := range c.pods() {
		if p.Spec.NodeName == "" {
			return fmt.Sprintf("pod %s with %s CPUs waits", p.Name, c.cpu[p.Labels["app"]])
		}
		used[p.Spec.NodeName] = true
	}
	for _, e := range vms {
		if !used[e.Name] {
			return fmt.Sprintf("VM %s runs no pod", e.Name)
		}
	}
	for _, n := range c.nodes() {
		if !slices.ContainsFunc(vms, func(e v1alpha1.VMStatus) bool { return e.Name == n.Name }) {
			return fmt.Sprintf("node %s has no VM", n.Name)
		}
		if c.version != "" && n.Status.NodeInfo.KubeletVersion != "v"+c.version {
			return fmt.Sprintf("node %s has %s, not %s", n.Name, n.Status.NodeInfo.KubeletVersion, c.version)
		}
		if n.Spec.Unschedulable {
			return fmt.Sprintf("node %s is cordoned", n.Name)
		}
	}
	return ""
}
