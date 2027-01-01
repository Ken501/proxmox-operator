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
	install  func() string        // the version that a new node gets right now
	kubelets map[string]string    // VM and when it was created, and its version, also when its node comes back
	spread   int32                // the pods must be spread evenly, over at least this many nodes; 0 turns it off
	class    string               // StorageClass of the pods' volumes, "" for pods without
	claims   map[string]int       // app → how far its volume is
	away     string               // app whose volume no node of the pool can use
	local    string               // app whose volume stays on the node that it was created on
	home     string               // that node
	stuck    map[string]error     // app → why its pod can't be evicted
}

// How far a pod's volume is, one step at a tick.
const (
	claimMissing = iota
	claimWaits   // for the pod's node
	claimBinds   // a node is chosen, and the volume is being created
	claimBound
)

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
		if c.class != "" {
			p.Spec.Volumes = []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: app}}}}
		}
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
		if c.class != "" && !c.volume(p.Labels["app"], "") {
			continue
		}
		need := p.Spec.Containers[0].Resources.Requests.Cpu().MilliValue()
		for node, left := range free {
			fewest := slices.Min(slices.Collect(maps.Values(on)))
			if len(on) < int(c.spread) {
				fewest = 0
			}
			if left < need || c.spread > 0 && on[node] > fewest {
				continue
			}
			if c.class != "" && p.Labels["app"] == c.local && c.home != "" && c.home != node {
				continue
			}
			if c.class != "" && !c.volume(p.Labels["app"], node) {
				break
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

// volume takes the volume of an app a step further, and reports whether its pod can be placed: a
// claim comes later than the pod, and its volume is created once there is a node for the pod. An app
// that comes back finds its volume again. Node is where the pod can go, "" when that isn't known yet.
func (c *chaosPods) volume(app, node string) bool {
	c.t.Helper()
	if app == c.away && c.claims[app] == claimBound {
		return false
	}
	step := c.claims[app]
	switch {
	case step == claimMissing:
		claimOf(c.t, app, &c.class, nil)
	case step == claimWaits && node == "" && app != c.away:
		return true
	case step == claimWaits, step == claimBinds:
		var claim corev1.PersistentVolumeClaim
		if err := k8sClient.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: app}, &claim); err != nil {
			c.t.Fatal(err)
		}
		if step == claimBinds {
			claim.Status.Phase = corev1.ClaimBound
			if err := k8sClient.Status().Update(context.Background(), &claim); err != nil {
				c.t.Fatal(err)
			}
			break
		}
		var nodes *corev1.VolumeNodeAffinity
		tied := func(key, value string) *corev1.VolumeNodeAffinity {
			return &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: key, Operator: corev1.NodeSelectorOpIn, Values: []string{value},
			}}}}}}
		}
		switch app {
		case c.away:
			nodes = tied("zone", "c")
		case c.local:
			c.home = node
			c.note("the volume of %s stays on %s", app, node)
			nodes = tied(corev1.LabelHostname, node)
		}
		createForTest(c.t, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: app}, Spec: corev1.PersistentVolumeSpec{
			AccessModes: claim.Spec.AccessModes, Capacity: claim.Spec.Resources.Requests, StorageClassName: c.class,
			ClaimRef:               &corev1.ObjectReference{Kind: "PersistentVolumeClaim", Namespace: claim.Namespace, Name: claim.Name, UID: claim.UID},
			NodeAffinity:           nodes,
			PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "csi.example.com", VolumeHandle: app}},
		}})
		claim.Spec.VolumeName = app
		if err := k8sClient.Update(context.Background(), &claim); err != nil {
			c.t.Fatal(err)
		}
	default:
		return true
	}
	c.claims[app]++
	c.note("volume of %s: step %d", app, c.claims[app])
	return false
}

// lost reports whether no new node helps the pod of an app, because of its volume.
func (c *chaosPods) lost(app string) bool {
	return app == c.away && c.away != "" || app == c.local && c.home != "" && !slices.ContainsFunc(c.nodes(), func(n corev1.Node) bool { return n.Name == c.home })
}

// installed tells the version of a VM's kubelet, which stays what it was when the VM joined first.
func (c *chaosPods) installed(e v1alpha1.VMStatus) {
	if c.version == "" {
		return
	}
	id := e.Name + "@" + e.CreatedAt.String()
	if c.kubelets[id] == "" {
		c.kubelets[id] = c.install()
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

// held are the nodes with a pod that can't be evicted, or can't run anywhere else.
func (c *chaosPods) held() map[string]bool {
	c.t.Helper()
	nodes := map[string]bool{}
	for _, p := range c.pods() {
		if c.stuck[p.Labels["app"]] != nil || p.Labels["app"] == c.local && c.local != "" && p.Spec.NodeName == c.home {
			nodes[p.Spec.NodeName] = true
		}
	}
	return nodes
}

// wrong says what isn't as it should be once everything has settled: every pod runs, and every node
// is needed.
func (c *chaosPods) wrong(vms []v1alpha1.VMStatus) string {
	used := map[string]bool{}
	for _, p := range c.pods() {
		if c.lost(p.Labels["app"]) {
			continue
		}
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
	held := c.held()
	for _, n := range c.nodes() {
		if !slices.ContainsFunc(vms, func(e v1alpha1.VMStatus) bool { return e.Name == n.Name }) {
			return fmt.Sprintf("node %s has no VM", n.Name)
		}
		if c.version != "" && !held[n.Name] && n.Status.NodeInfo.KubeletVersion != "v"+c.version {
			return fmt.Sprintf("node %s has %s, not %s", n.Name, n.Status.NodeInfo.KubeletVersion, c.version)
		}
		if n.Spec.Unschedulable {
			return fmt.Sprintf("node %s is cordoned", n.Name)
		}
	}
	return ""
}
