// Package fit works out how many new VMs pending pods need. It only calculates: it reads
// nothing from Kubernetes and changes nothing.
//
// It judges carefully. A pod with a constraint that it can't judge gets no VM, and a reason:
// a VM that turns out to be useless costs more than one that is missing.
package fit

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	resourcehelper "k8s.io/component-helpers/resource"
	schedulinghelper "k8s.io/component-helpers/scheduling/corev1"
	"k8s.io/component-helpers/scheduling/corev1/nodeaffinity"
)

// Shape describes the VMs of a pool.
type Shape struct {
	Cores  int32
	Memory resource.Quantity
	// Disk is the size of the boot disk, nil when it isn't known.
	Disk *resource.Quantity
	// Labels and Taints are those the VMs' nodes register with, without PerVM labels.
	Labels map[string]string
	Taints []corev1.Taint
	// PerVM are the labels whose value differs between the VMs of the pool. What a pod asks
	// of them can't be judged for a VM that doesn't exist yet.
	PerVM []string
	// Offer is what nodes of this shape have offered to pods, nil when there was none yet. It is
	// then estimated.
	Offer corev1.ResourceList
	// Extended are the extended resources that the nodes will offer, whatever Offer says of them.
	Extended corev1.ResourceList
	// DaemonSets are the cluster's; the ones that will run on the VMs take their share.
	DaemonSets []appsv1.DaemonSet
}

// maxPods is how many pods a kubelet runs by default.
const maxPods = 110

// evictionThreshold is the memory a kubelet keeps free by default.
var evictionThreshold = resource.MustParse("100Mi")

// Node returns the Kubernetes node that a new VM of this shape will be, before any pending
// pod runs on it. It has no name, and its allocatable resources are what is left for pods.
func (s Shape) Node() *corev1.Node {
	labels := map[string]string{corev1.LabelOSStable: "linux", corev1.LabelArchStable: "amd64"} // what Proxmox VE runs on
	free := s.Offer.DeepCopy()
	if free == nil {
		free = s.estimate()
	}
	maps.Copy(free, s.Extended.DeepCopy())
	maps.Copy(labels, s.Labels)
	for _, key := range s.perVM() {
		delete(labels, key)
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Labels: labels},
		Spec:       corev1.NodeSpec{Taints: s.Taints},
		Status:     corev1.NodeStatus{Allocatable: free},
	}
	for _, ds := range s.DaemonSets {
		pod := &corev1.Pod{Spec: ds.Spec.Template.Spec}
		if admits(node, pod) != nil {
			continue
		}
		take(free, pod)
	}
	return node
}

// Free returns a node as it is now, with only what the pods on it leave free as allocatable.
func Free(node *corev1.Node, pods []corev1.Pod) *corev1.Node {
	node = node.DeepCopy()
	free := node.Status.Allocatable
	for i := range pods {
		if phase := pods[i].Status.Phase; phase == corev1.PodSucceeded || phase == corev1.PodFailed {
			continue
		}
		take(free, &pods[i])
	}
	return node
}

// take subtracts what a pod requests.
func take(free corev1.ResourceList, pod *corev1.Pod) {
	for name, q := range requests(pod) {
		if left, ok := free[name]; ok {
			left.Sub(q)
			free[name] = left
		}
	}
}

// estimate returns what a VM offers to pods, rather too little than too much: the kernel
// keeps a part of the memory, and the kubelet some more.
func (s Shape) estimate() corev1.ResourceList {
	memory := *resource.NewQuantity(s.Memory.Value()/10*9, resource.BinarySI)
	memory.Sub(evictionThreshold)
	free := corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewQuantity(int64(s.Cores), resource.DecimalSI),
		corev1.ResourceMemory: memory,
		corev1.ResourcePods:   *resource.NewQuantity(maxPods, resource.DecimalSI),
	}
	if s.Disk != nil {
		// The system is on it too, and the kubelet keeps a tenth free.
		free[corev1.ResourceEphemeralStorage] = *resource.NewQuantity(s.Disk.Value()/10*7, resource.BinarySI)
	}
	return free
}

func (s Shape) perVM() []string { return append([]string{corev1.LabelHostname}, s.PerVM...) }

// Volume is where a volume of a pod can be used.
type Volume struct {
	// Name says what decides it, such as "PersistentVolume pv-1".
	Name string
	// Nodes selects the nodes, nil for all of them.
	Nodes *corev1.NodeSelector
}

// Volumes finds where a pod's volume can be used. The volume has a PersistentVolumeClaim, or
// is a generic ephemeral volume. The error says why it can't be used on any node, or can't be
// told.
type Volumes func(pod *corev1.Pod, v *corev1.Volume) (Volume, error)

// Judge returns why a pending pod can't run on a new VM of this shape, whose node Node
// returned, or why that can't be told. It returns nil when it can.
func (s Shape) Judge(node *corev1.Node, pod *corev1.Pod, volumes Volumes) error {
	if n := pod.Status.NominatedNodeName; n != "" {
		return fmt.Errorf("it is about to run on node %s, once other pods have made room", n)
	}
	if err := s.judgeable(pod); err != nil {
		return err
	}
	if err := admits(node, pod); err != nil {
		return err
	}
	if err := fitsVolumes(node, pod, volumes); err != nil {
		return err
	}
	for _, ds := range s.DaemonSets {
		if on := podOf(&ds); admits(node, on) == nil && Apart(pod, []corev1.Pod{*on}) != nil {
			return fmt.Errorf("it can't share a node with the pods of DaemonSet %s/%s", ds.Namespace, ds.Name)
		}
	}
	want := requests(pod)
	for _, name := range slices.Sorted(maps.Keys(want)) {
		q := want[name]
		if free, ok := node.Status.Allocatable[name]; !q.IsZero() && (!ok || q.Cmp(free) > 0) {
			return fmt.Errorf("it requests %s %s, and a VM of this pool has %s for pods", q.String(), name, free.String())
		}
	}
	return nil
}

// podOf returns a pod as a DaemonSet creates it.
func podOf(ds *appsv1.DaemonSet) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ds.Namespace, Labels: ds.Spec.Template.Labels}, Spec: ds.Spec.Template.Spec}
}

// judgeable returns an error for constraints that depend on more than one new node.
func (s Shape) judgeable(pod *corev1.Pod) error {
	spec := &pod.Spec
	if err := joinable(pod); err != nil {
		return err
	}
	if _, err := rules(pod); err != nil {
		return err
	}
	if err := spreadable(pod); err != nil {
		return err
	}
	if len(spec.ResourceClaims) > 0 {
		return errors.New("resource claims aren't supported")
	}
	for _, list := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for _, c := range list {
			if slices.ContainsFunc(c.Ports, func(p corev1.ContainerPort) bool { return p.HostPort != 0 }) {
				return errors.New("host ports aren't supported")
			}
		}
	}
	for _, key := range s.perVM() {
		if _, ok := spec.NodeSelector[key]; ok || affinityUses(spec.Affinity, key) {
			return fmt.Errorf("it selects nodes by %s, which isn't known before a VM exists", key)
		}
	}
	return nil
}

// affinityUses reports whether the required node affinity looks at a label, or at a node's
// name, which is never known for a new VM.
func affinityUses(a *corev1.Affinity, key string) bool {
	if a == nil || a.NodeAffinity == nil || a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return false
	}
	return slices.ContainsFunc(a.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms, func(t corev1.NodeSelectorTerm) bool {
		return len(t.MatchFields) > 0 || slices.ContainsFunc(t.MatchExpressions, func(r corev1.NodeSelectorRequirement) bool { return r.Key == key })
	})
}

// admits returns why the scheduler would keep a pod off a node because of the node's labels
// and taints.
func admits(node *corev1.Node, pod *corev1.Pod) error {
	switch ok, err := nodeaffinity.GetRequiredNodeAffinity(pod).Match(node); {
	case err != nil:
		return fmt.Errorf("its node affinity is invalid: %w", err)
	case !ok:
		return errors.New("its node selector or node affinity doesn't match the pool's labels")
	}
	hard := func(t *corev1.Taint) bool { return t.Effect != corev1.TaintEffectPreferNoSchedule }
	if t, found := schedulinghelper.FindMatchingUntoleratedTaint(logr.Discard(), node.Spec.Taints, pod.Spec.Tolerations, hard, false); found {
		return fmt.Errorf("it doesn't tolerate the pool's taint %s", t.ToString())
	}
	return nil
}

// fitsVolumes returns why a pod's volumes keep it off a node.
func fitsVolumes(node *corev1.Node, pod *corev1.Pod, volumes Volumes) error {
	for i := range pod.Spec.Volumes {
		v := &pod.Spec.Volumes[i]
		if v.PersistentVolumeClaim == nil && v.Ephemeral == nil {
			continue
		}
		where, err := volumes(pod, v)
		if err != nil {
			return err
		}
		if where.Nodes == nil {
			continue
		}
		selector, err := nodeaffinity.NewNodeSelector(where.Nodes)
		if err != nil {
			return fmt.Errorf("%s: %w", where.Name, err)
		}
		// A volume that is tied to a node names that node, so a new one never matches.
		if !selector.Match(node) {
			return fmt.Errorf("%s is tied to other nodes", where.Name)
		}
	}
	return nil
}

// requests returns what a pod requests, with the place it takes among the node's pods.
func requests(pod *corev1.Pod) corev1.ResourceList {
	list := resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{})
	list[corev1.ResourcePods] = *resource.NewQuantity(1, resource.DecimalSI)
	return list
}

// Ties are what the places of pending pods depend on, besides their own node.
type Ties struct {
	Spreads Spreads
	Groups  Groups
}

// Pack returns how many VMs, besides the coming ones that no pod runs on yet, the pods need.
// Each pod must have passed Judge for node. It never returns more than most; left is how many
// pods had no room then.
func Pack(node *corev1.Node, pods []*corev1.Pod, ties Ties, coming, most int) (vms, left int) {
	all, without := pack(node, pods, ties, empty(node, coming), coming+most, related(pods, ties.Spreads))
	return len(all) - coming, len(without)
}

// Split divides the pods into those that the coming VMs take, packed as Pack does, and the
// others. The pods in first take their place on the VMs before them.
func Split(node *corev1.Node, first, pods []*corev1.Pod, ties Ties, coming int) (in, out []*corev1.Pod) {
	related := related(first, ties.Spreads) || related(pods, ties.Spreads)
	vms, _ := pack(node, first, ties, empty(node, coming), coming, related)
	_, out = pack(node, pods, ties, vms, coming, related)
	for _, pod := range pods {
		if !slices.Contains(out, pod) {
			in = append(in, pod)
		}
	}
	return in, out
}

// vm is a VM that pods are packed on.
type vm struct {
	free map[corev1.ResourceName]int64
	on   []packed // only kept when some of the pods depend on others
}

// packed is a pod with the rules it brings.
type packed struct {
	pod     *corev1.Pod
	rules   []rule
	spreads []Spread
}

// takes reports whether the pods on a VM let another one join them, when there are so many VMs.
func (v vm) takes(p packed, vms int) bool {
	for i := range p.spreads {
		s := &p.spreads[i]
		n := 0
		for _, o := range v.on {
			if s.counts(o.pod) {
				n++
			}
		}
		if !s.allows(n, vms) {
			return false
		}
	}
	return !slices.ContainsFunc(v.on, func(o packed) bool { return excludes(p.rules, o.pod) || excludes(o.rules, p.pod) })
}

// empty returns n VMs without pods.
func empty(node *corev1.Node, n int) []vm {
	free := make([]vm, 0, n)
	for range n {
		free = append(free, vm{free: amounts(node.Status.Allocatable)})
	}
	return free
}

// related reports whether the place of any of the pods depends on where others are.
func related(pods []*corev1.Pod, spreads Spreads) bool {
	return slices.ContainsFunc(pods, func(pod *corev1.Pod) bool { return len(antiAffinity(pod)) > 0 || len(spreads[pod]) > 0 })
}

// item is what has a place on one VM: a pod, or several that must share it.
type item struct {
	pods  []packed
	name  string
	want  map[corev1.ResourceName]int64
	share float64 // of a VM, by the resource it needs most of
}

// itemsOf returns the pods as they are placed on VMs of a size, the largest first: the small ones
// then fill the gaps. With related, they have what depends on where the others are.
func itemsOf(size map[corev1.ResourceName]int64, pods []*corev1.Pod, ties Ties, related bool) []item {
	items := make([]item, 0, len(pods))
	at := map[*group]int{}
	for _, pod := range pods {
		one := packed{pod: pod}
		if related {
			one.rules, _ = rules(pod)
			one.spreads = ties.Spreads[pod]
		}
		if m := ties.Groups[pod]; m != nil {
			if i, ok := at[m.group]; ok {
				items[i].pods, items[i].want = append(items[i].pods, one), sum(items[i].want, m.want)
				continue
			}
			at[m.group] = len(items)
		}
		items = append(items, item{pods: []packed{one}, name: pod.Namespace + "/" + pod.Name, want: amounts(requests(pod))})
	}
	for i := range items {
		for name, n := range items[i].want {
			if size[name] > 0 {
				items[i].share = max(items[i].share, float64(n)/float64(size[name]))
			}
		}
	}
	slices.SortFunc(items, func(a, b item) int {
		return cmp.Or(cmp.Compare(b.share, a.share), cmp.Compare(a.name, b.name))
	})
	return items
}

// admits reports whether a VM has room for an item, when there are so many VMs.
func (v vm) admits(it item, vms int) bool {
	return holds(v.free, it.want) && !slices.ContainsFunc(it.pods, func(p packed) bool { return !v.takes(p, vms) })
}

// add puts an item on a VM. With related, the VM remembers its pods.
func (v *vm) add(it item, related bool) {
	for name, n := range it.want {
		v.free[name] -= n
	}
	if related {
		v.on = append(v.on, it.pods...)
	}
}

// pack places the pods on the VMs, and on new ones while there are fewer than most. It returns
// all VMs, and the pods that had no room. With related, it looks at where the other pods are.
func pack(node *corev1.Node, pods []*corev1.Pod, ties Ties, vms []vm, most int, related bool) (all []vm, without []*corev1.Pod) {
	size := amounts(node.Status.Allocatable)
	for _, it := range itemsOf(size, pods, ties, related) {
		i := slices.IndexFunc(vms, func(v vm) bool { return v.admits(it, len(vms)) })
		if i < 0 {
			if len(vms) >= most || !holds(size, it.want) {
				for _, p := range it.pods {
					without = append(without, p.pod)
				}
				continue
			}
			vms = append(vms, vm{free: maps.Clone(size)})
			i = len(vms) - 1
		}
		vms[i].add(it, related)
	}
	return vms, without
}

func holds(free, want map[corev1.ResourceName]int64) bool {
	for name, n := range want {
		if n > free[name] {
			return false
		}
	}
	return true
}

// amounts returns the resources as numbers, CPU in thousandths of a core.
func amounts(list corev1.ResourceList) map[corev1.ResourceName]int64 {
	out := make(map[corev1.ResourceName]int64, len(list))
	for name, q := range list {
		if name == corev1.ResourceCPU {
			out[name] = q.MilliValue()
		} else {
			out[name] = q.Value()
		}
	}
	return out
}
