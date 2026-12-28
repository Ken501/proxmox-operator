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

// Volumes returns the PersistentVolume that a claim of a pod is bound to.
type Volumes func(pod *corev1.Pod, claim string) (*corev1.PersistentVolume, error)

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
	want := requests(pod)
	for _, name := range slices.Sorted(maps.Keys(want)) {
		q := want[name]
		if free, ok := node.Status.Allocatable[name]; !q.IsZero() && (!ok || q.Cmp(free) > 0) {
			return fmt.Errorf("it requests %s %s, and a VM of this pool has %s for pods", q.String(), name, free.String())
		}
	}
	return nil
}

// judgeable returns an error for constraints that depend on more than one new node.
func (s Shape) judgeable(pod *corev1.Pod) error {
	spec := &pod.Spec
	if a := spec.Affinity; a != nil {
		if a.PodAffinity != nil && len(a.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution) > 0 {
			return errors.New("required pod affinity isn't supported")
		}
		if a.PodAntiAffinity != nil && len(a.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution) > 0 {
			return errors.New("required pod anti-affinity isn't supported")
		}
	}
	for _, c := range spec.TopologySpreadConstraints {
		if c.WhenUnsatisfiable == corev1.DoNotSchedule {
			return errors.New("topology spread constraints with DoNotSchedule aren't supported")
		}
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
	for _, v := range pod.Spec.Volumes {
		if v.Ephemeral != nil {
			return fmt.Errorf("the generic ephemeral volume %s isn't supported", v.Name)
		}
		if v.PersistentVolumeClaim == nil {
			continue
		}
		claim := v.PersistentVolumeClaim.ClaimName
		pv, err := volumes(pod, claim)
		if err != nil {
			return fmt.Errorf("PersistentVolumeClaim %s: %w", claim, err)
		}
		if pv == nil {
			return fmt.Errorf("PersistentVolumeClaim %s isn't bound yet", claim)
		}
		if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
			continue
		}
		selector, err := nodeaffinity.NewNodeSelector(pv.Spec.NodeAffinity.Required)
		if err != nil {
			return fmt.Errorf("PersistentVolume %s: %w", pv.Name, err)
		}
		// A volume that is tied to a node names that node, so a new one never matches.
		if !selector.Match(node) {
			return fmt.Errorf("PersistentVolume %s is tied to other nodes", pv.Name)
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

// Pack returns how many VMs, besides the coming ones that no pod runs on yet, the pods need.
// Each pod must have passed Judge for node. It never returns more than most; left is how many
// pods had no room then.
func Pack(node *corev1.Node, pods []*corev1.Pod, coming, most int) (vms, left int) {
	free, without := pack(node, pods, empty(node, coming), coming+most)
	return len(free) - coming, len(without)
}

// Split divides the pods into those that the coming VMs take, packed as Pack does, and the
// others. The pods in first take their place on the VMs before them.
func Split(node *corev1.Node, first, pods []*corev1.Pod, coming int) (in, out []*corev1.Pod) {
	free, _ := pack(node, first, empty(node, coming), coming)
	_, out = pack(node, pods, free, coming)
	for _, pod := range pods {
		if !slices.Contains(out, pod) {
			in = append(in, pod)
		}
	}
	return in, out
}

// empty returns what n VMs offer.
func empty(node *corev1.Node, n int) []map[corev1.ResourceName]int64 {
	free := make([]map[corev1.ResourceName]int64, 0, n)
	for range n {
		free = append(free, amounts(node.Status.Allocatable))
	}
	return free
}

// pack places the pods on VMs that have free left, and on new ones while there are fewer than
// most. It returns what is left on each, and the pods that had no room.
func pack(node *corev1.Node, pods []*corev1.Pod, free []map[corev1.ResourceName]int64, most int) (left []map[corev1.ResourceName]int64, without []*corev1.Pod) {
	size := amounts(node.Status.Allocatable)
	type item struct {
		pod   *corev1.Pod
		name  string
		want  map[corev1.ResourceName]int64
		share float64 // of a VM, by the resource it needs most of
	}
	items := make([]item, 0, len(pods))
	for _, pod := range pods {
		it := item{pod: pod, name: pod.Namespace + "/" + pod.Name, want: amounts(requests(pod))}
		for name, n := range it.want {
			if size[name] > 0 {
				it.share = max(it.share, float64(n)/float64(size[name]))
			}
		}
		items = append(items, it)
	}
	// The largest first: the small ones then fill the gaps.
	slices.SortFunc(items, func(a, b item) int {
		return cmp.Or(cmp.Compare(b.share, a.share), cmp.Compare(a.name, b.name))
	})
	for _, it := range items {
		i := slices.IndexFunc(free, func(f map[corev1.ResourceName]int64) bool { return holds(f, it.want) })
		if i < 0 {
			if len(free) >= most || !holds(size, it.want) {
				without = append(without, it.pod)
				continue
			}
			free = append(free, maps.Clone(size))
			i = len(free) - 1
		}
		for name, n := range it.want {
			free[i][name] -= n
		}
	}
	return free, without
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
