package controller

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/fit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// Adding VMs for pods that the scheduler can't place.

const (
	// podSettle is how long a pod must have been unschedulable before it counts. Many find
	// their place within seconds, for example when a rollout ends. It also bounds how often
	// new pods start a check.
	podSettle = 10 * time.Second
	// nodeSettle is how long a node must have been Ready before its VM no longer counts as
	// on its way: the scheduler needs a moment to place the waiting pods on it.
	nodeSettle = time.Minute
	// nodeLost is how long a node must have been away before its VM no longer counts as on its
	// way. By default, Kubernetes gives up on the node's pods after that time too.
	nodeLost = 5 * time.Minute
	// demandRequeue is how often pods that keep waiting are looked at again.
	demandRequeue = 30 * time.Second
	// maxPodEvents bounds the events about pods in one check, and podEventPause how often
	// there is one about the same pod.
	maxPodEvents  = 10
	podEventPause = 10 * time.Minute
)

// told is what the last event on a pod that no VM is added for said, and when.
type told struct {
	why string
	at  time.Time
}

// perVMLabels are the operator's labels that differ between the VMs of a pool.
var perVMLabels = []string{proxmoxNodeLabel, vmidLabel}

func scalesForPods(np *v1alpha1.VMNodePool) bool {
	return np.Spec.Scaling != nil && np.Spec.Scaling.PendingPods
}

// target is how many VMs a node pool should have: its replicas, and what pending pods needed.
func target(np *v1alpha1.VMNodePool) int {
	return max(int(ptrValue(np.Spec.Replicas)), int(np.Status.DesiredReplicas))
}

// candidate is a node pool that can take pending pods.
type candidate struct {
	pool *v1alpha1.VMNodePool
	// kinds are the VMs it can get, one for each size, the smallest first.
	kinds []kind
	// ready are the nodes of its VMs that have been Ready for nodeSettle.
	ready  []*corev1.Node
	coming int // VMs that will have a node, also the ones not created yet
	begun  int // those of them that exist in Proxmox, or are being created
	// full is set when no Proxmox node has been able to take another VM for a while, or when
	// the pool's VMs fail.
	full bool
	// stuck are VMs that should have joined long ago, and have no node.
	stuck []string
	// lacking are VMs whose node should have offered something long ago, and what.
	lacking []string
	room    int // how many more VMs the limits allow, with one size
	// may reports whether the limits allow these VMs, by their number of each kind, besides
	// those that exist and the replicas.
	may func(add []int) bool
}

// kind is a VM of one size that a node pool can get.
type kind struct {
	size  vmSize
	offer fit.Offer
	// coming and begun are those of the candidate's that have this size.
	coming, begun int
}

// demand raises the number of VMs the node pool should have when pending pods need more. The
// number is part of the status, which is stored before anything is created: a replica that
// takes over then doesn't add the VMs a second time.
func (p *pass) demand(ctx context.Context) {
	if p.deleting {
		return
	}
	np := p.nodePool
	if !scalesForPods(np) || np.Status.ObservedGeneration != np.Generation {
		np.Status.CreateFailures = nil // a new spec may work
	}
	if !scalesForPods(np) {
		np.Status.DesiredReplicas, np.Status.NodeOffer = 0, nil
		np.Status.PlannedVMs, np.Status.SizeOffers = nil, nil
		p.keepAll(ctx)
		meta.RemoveStatusCondition(&np.Status.Conditions, v1alpha1.ConditionScaling)
		return
	}
	want := target(np)
	if l := np.Spec.Limits; l != nil && l.MaxVMs != nil {
		want = min(want, int(*l.MaxVMs))
	}
	np.Status.DesiredReplicas = int32(want) //nolint:gosec // at most maxVMs
	c, err := p.addForPods(ctx)
	p.trimPlan()
	if err != nil {
		// Without a full picture, the number stays as it is.
		ctrl.LoggerFrom(ctx).Info("couldn't look for pending pods; trying again", "error", err.Error())
		c = unknown(v1alpha1.ReasonReadError, "%v", err)
		p.recheck = demandRequeue
	} else if p.podsRead {
		p.removeEmpty(ctx)
		last := p.lastCheck()
		if last.held > 0 {
			c.Message += fmt.Sprintf("; disruption.budgets keep %d empty node(s) for now", last.held)
		}
		if len(last.underused) > 0 {
			c.Message += "; " + list(last.underused, "; ")
		}
	} else {
		p.keepAll(ctx) // it can't tell whether pods need the nodes
	}
	c.Type, c.ObservedGeneration = v1alpha1.ConditionScaling, np.Generation
	meta.SetStatusCondition(&np.Status.Conditions, c)
}

func (p *pass) addForPods(ctx context.Context) (metav1.Condition, error) {
	np := p.nodePool
	if !p.ScaleForPods {
		return notReady(v1alpha1.ReasonNotAllowed, "the operator may not read pods: set the Helm value scaleForPendingPods to true"), nil
	}
	var configs v1alpha1.HostConfigList
	if err := p.List(ctx, &configs); err != nil {
		return metav1.Condition{}, fmt.Errorf("listing HostConfigs: %w", err)
	}
	if joinOf(np, configs.Items) == nil {
		return notReady(v1alpha1.ReasonNotJoined, "no HostConfig joins the VMs to Kubernetes, or it is paused, so new ones couldn't run pods"), nil
	}
	pods, err := p.pendingPods(ctx)
	if err != nil {
		return metav1.Condition{}, err
	}
	p.podsRead = true
	p.forgetTried(pods)
	if len(pods) == 0 {
		p.wantFewer(target(np))
		return metav1.Condition{Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonActive, Message: "no pods are waiting for a VM"}, nil
	}
	p.recheck = demandRequeue

	pools, err := p.candidates(ctx, configs.Items)
	if err != nil {
		return metav1.Condition{}, err
	}
	for _, c := range pools {
		if c.pool.Name == np.Name {
			p.stuck, p.lacking = c.stuck, c.lacking
		}
	}
	var own *candidate
	var mine []*corev1.Pod
	left := map[*corev1.Pod]string{}
	volumes := p.volumes(ctx)
	var rest []*corev1.Pod
	for _, pod := range pods {
		if node := p.reopened(ctx, pools, pod, volumes); node != "" {
			left[pod] = fmt.Sprintf("node %s was about to be removed because it was empty, and stays for it", node)
			continue
		}
		rest = append(rest, pod)
	}
	spreads, rest, err := p.spreads(ctx, rest, left)
	if err != nil {
		return metav1.Condition{}, err
	}
	places := takers(pools, rest, volumes, left)
	rest = slices.DeleteFunc(rest, func(pod *corev1.Pod) bool { return len(places[pod]) == 0 })
	groups, alone, err := fit.Join(rest, places, offersOf(pools), p.matching(ctx))
	if err != nil {
		return metav1.Condition{}, err
	}
	maps.Copy(left, alone)
	rest = slices.DeleteFunc(rest, func(pod *corev1.Pod) bool { return alone[pod] != "" })
	ties := fit.Ties{Spreads: spreads, Groups: groups}
	chosen, moved := assign(pools, places, rest, ties)
	for _, pod := range rest {
		if c := chosen[pod]; c != nil && c.pool.Name == np.Name {
			own, mine = c, append(mine, pod)
		}
	}
	p.outside = moved[np.Name]
	if len(mine) > 0 {
		if mine, err = p.withoutPlace(ctx, own, mine, volumes, ties, left); err != nil {
			return metav1.Condition{}, err
		}
	}
	var vms, without int
	plan := ""
	if len(mine) > 0 && len(own.kinds) > 1 {
		if mine, vms, without, plan, err = p.chooseSizes(ctx, own, mine, placesIn(pools, own, places), ties, left); err != nil {
			return metav1.Condition{}, err
		}
	} else if len(mine) > 0 {
		node := own.kinds[0].offer.Node
		needed, _ := fit.Pack(node, mine, ties, 0, own.coming)
		own.coming -= p.wantFewer(own.coming - needed)
		if vms, without = fit.Pack(node, mine, ties, own.coming, own.room); vms > 0 && own.coming == 0 {
			// Whether a VM helped can only be told once all have arrived.
			if mine = p.withoutTried(mine, groups, left); len(mine) > 0 {
				vms, without = fit.Pack(node, mine, ties, own.coming, own.room)
			}
		}
	}
	p.waiting = len(mine) > 0
	p.tell(pods, left)
	if len(mine) == 0 {
		p.wantFewer(target(np))
		return metav1.Condition{Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonActive, Message: "no pods are waiting for a VM of this pool" + describeLeft(left)}, nil
	}

	if vms > 0 {
		p.tryPods, p.tryAgain = mine, own.coming == 0
		np.Status.DesiredReplicas += int32(vms)
		text := fmt.Sprintf("adding %d VM(s) for %d pending pod(s), such as %s/%s%s", vms, len(mine), mine[0].Namespace, mine[0].Name, plan)
		ctrl.LoggerFrom(ctx).Info(text, "reason", "ScalingUp", "desiredReplicas", np.Status.DesiredReplicas)
		record(p.Recorder, np, normal, "ScalingUp", text)
	}
	if without > 0 {
		return notReady(v1alpha1.ReasonLimitReached, "%d of %d pending pod(s) need more VMs than the limits allow%s", without, len(mine), describeLeft(left)), nil
	}
	return metav1.Condition{Status: metav1.ConditionTrue, Reason: v1alpha1.ReasonActive, Message: fmt.Sprintf("%d pending pod(s) wait for %d VM(s) that are on their way%s", len(mine), own.coming+vms, describeLeft(left))}, nil
}

// wantFewer lowers the number of VMs the node pool should have by up to n, and returns by how
// many. Only VMs that couldn't be created yet go this way, for example because Proxmox had no
// room: the pods that needed them are gone, or have found a place.
func (p *pass) wantFewer(n int) int {
	np := p.nodePool
	want := target(np)
	n = min(n, want-len(activeVMs(np.Status.VMs)), want-int(ptrValue(np.Spec.Replicas)))
	if p.settling || n <= 0 { // the pods that settle may need them
		return 0
	}
	np.Status.DesiredReplicas = int32(want - n) //nolint:gosec // less than it was
	return n
}

// joinOf returns the HostConfig that joins a node pool's VMs to Kubernetes, nil when none does.
func joinOf(np *v1alpha1.VMNodePool, configs []v1alpha1.HostConfig) *v1alpha1.HostConfig {
	for i := range configs {
		hc := &configs[i]
		if ref := hc.Spec.VMNodePoolRef; ref != nil && ref.Name == np.Name && joins(hc) {
			return hc
		}
	}
	return nil
}

// joinedBefore reports whether a HostConfig has joined a VM to Kubernetes, and did so before then.
func joinedBefore(hc *v1alpha1.HostConfig, e *v1alpha1.VMStatus, then time.Time) bool {
	return joinsCluster(hc) && slices.ContainsFunc(hc.Status.Hosts, func(h v1alpha1.HostStatus) bool {
		return h.Name == e.Name && h.State == v1alpha1.HostConfigured && h.LastRunTime != nil && h.LastRunTime.Time.Before(then) &&
			(e.CreatedAt == nil || !h.LastRunTime.Before(e.CreatedAt)) // otherwise an earlier VM of that name has
	})
}

// joinsCluster reports whether a HostConfig joins its hosts to Kubernetes, in either way.
func joinsCluster(hc *v1alpha1.HostConfig) bool {
	return hc.Spec.KubeadmJoin != nil || agentOf(hc) != nil
}

// joinLabels are the labels that a HostConfig itself gives its nodes.
func joinLabels(hc *v1alpha1.HostConfig) map[string]string {
	if hc.Spec.KubeadmJoin != nil {
		return hc.Spec.KubeadmJoin.Labels
	}
	if a := agentOf(hc); a != nil {
		return a.labels
	}
	return nil
}

// joins reports whether a HostConfig joins its node pool's VMs to Kubernetes.
func joins(hc *v1alpha1.HostConfig) bool {
	return hc.Spec.VMNodePoolRef != nil && joinsCluster(hc) && hc.DeletionTimestamp.IsZero() && !isPaused(hc)
}

// unschedulable returns since when the scheduler has had no place for a pod.
func unschedulable(pod *corev1.Pod) (since time.Time, ok bool) {
	if pod.Spec.NodeName != "" || !pod.DeletionTimestamp.IsZero() || pod.Status.Phase != corev1.PodPending {
		return since, false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
			return c.LastTransitionTime.Time, true
		}
	}
	return since, false
}

// pendingPods returns the pods that have been unschedulable for a while.
func (p *pass) pendingPods(ctx context.Context) ([]*corev1.Pod, error) {
	var list corev1.PodList
	if err := p.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing pods: %w", err)
	}
	var pods []*corev1.Pod
	for i := range list.Items {
		pod := &list.Items[i]
		since, ok := unschedulable(pod)
		if !ok {
			continue
		}
		if wait := podSettle - p.now().Sub(since); wait > 0 {
			p.recheck, p.settling = podSettle, true
			continue
		}
		pods = append(pods, pod)
	}
	slices.SortFunc(pods, func(a, b *corev1.Pod) int {
		return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name))
	})
	return pods, nil
}

// candidates returns the node pools that can take pending pods, the ones with the smallest
// VMs first.
func (p *pass) candidates(ctx context.Context, configs []v1alpha1.HostConfig) ([]*candidate, error) {
	var list v1alpha1.VMNodePoolList
	if err := p.List(ctx, &list); err != nil {
		return nil, fmt.Errorf("listing VMNodePools: %w", err)
	}
	var nodes corev1.NodeList
	if err := p.Reader.List(ctx, &nodes, client.HasLabels{nodePoolLabel}); err != nil {
		return nil, fmt.Errorf("listing nodes: %w", err)
	}
	var daemons appsv1.DaemonSetList
	if err := p.Reader.List(ctx, &daemons); err != nil {
		return nil, fmt.Errorf("listing DaemonSets: %w", err)
	}
	var pools []*candidate
	for i := range list.Items {
		np := &list.Items[i]
		usable := usableByStatus(np)
		if np.Name == p.nodePool.Name {
			np, usable = p.nodePool, p.problem == nil // newer than the cache
		}
		hc := joinOf(np, configs)
		if !usable || hc == nil || !scalesForPods(np) || isPaused(np) || !np.DeletionTimestamp.IsZero() {
			continue
		}
		pools = append(pools, p.candidate(np, hc, nodes.Items, daemons.Items))
	}
	slices.SortFunc(pools, func(a, b *candidate) int {
		return cmp.Or(a.kinds[0].size.compare(b.kinds[0].size), strings.Compare(a.pool.Name, b.pool.Name))
	})
	return pools, nil
}

// usableByStatus reports whether VMs could be created for a node pool when it was last checked.
func usableByStatus(np *v1alpha1.VMNodePool) bool {
	if !meta.IsStatusConditionTrue(np.Status.Conditions, v1alpha1.ConditionCloudInitConfigReady) {
		return false
	}
	c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionReady)
	return c != nil && c.Reason != v1alpha1.ReasonInvalidSpec && c.Reason != v1alpha1.ReasonNodeNotFound
}

func (p *pass) candidate(np *v1alpha1.VMNodePool, hc *v1alpha1.HostConfig, nodes []corev1.Node, daemons []appsv1.DaemonSet) *candidate {
	c := &candidate{pool: np}
	if np.Name == p.nodePool.Name {
		p.learnOffers(nodes)
	}
	for _, size := range sizesOf(np) {
		shape := fit.Shape{Cores: size.cores, Memory: *size.memory(), Disk: np.Spec.VM.DiskSize, Labels: map[string]string{}, PerVM: perVMLabels, DaemonSets: daemons, Offer: offerOf(np, size)}
		if k := np.Spec.Kubernetes; k != nil {
			maps.Copy(shape.Labels, k.Labels)
			shape.Taints = k.Taints
			shape.Extended = extendedOf(np)
		}
		maps.Copy(shape.Labels, joinLabels(hc))
		maps.Copy(shape.Labels, vmLabels(np, v1alpha1.VMStatus{}, size))
		if role := roleOf(np); p.LabelNodes && role != "" {
			shape.Labels[rolePrefix+role] = "" // set once the node has joined
		}
		c.kinds = append(c.kinds, kind{size: size, offer: fit.Offer{Shape: shape, Node: shape.Node()}})
	}
	lost := 0
	missing := map[string]corev1.ResourceName{}                             // by VM, what its node should offer for long
	var old []v1alpha1.VMStatus                                             // without a node, for too long
	arriving, stuck := make([]int, len(c.kinds)), make([]int, len(c.kinds)) // by kind
	var joined time.Time                                                    // when the newest VM with a working node was created
	for _, i := range activeVMs(np.Status.VMs) {
		at := slices.IndexFunc(nodes, func(n corev1.Node) bool {
			return n.Name == np.Status.VMs[i].Name && n.Labels[nodePoolLabel] == np.Name
		})
		if at < 0 {
			if joinedBefore(hc, &np.Status.VMs[i], p.now().Add(-nodeLost)) {
				lost++ // its node was deleted, and the kubelet doesn't register again by itself
				continue
			}
			if e := np.Status.VMs[i]; p.now().Sub(createdAt(e, p.now())) >= p.joinPatience() {
				old = append(old, e)
			}
			arriving[c.kindOf(sizeOf(np, &np.Status.VMs[i]))]++
			continue
		}
		node := &nodes[at]
		if !isNodeReady(node) {
			if since := readySince(node); !since.IsZero() && p.now().Sub(since) >= nodeLost {
				lost++
			} else {
				arriving[c.kindOf(sizeOf(np, &np.Status.VMs[i]))]++
			}
			continue
		}
		if name := lacks(np, node); name != "" {
			if e := np.Status.VMs[i]; p.now().Sub(createdAt(e, p.now())) >= p.joinPatience() {
				old = append(old, e)
				missing[e.Name] = name
			}
			arriving[c.kindOf(sizeOf(np, &np.Status.VMs[i]))]++
			continue
		}
		if p.now().Sub(readySince(node)) >= nodeSettle {
			c.ready = append(c.ready, node)
			if at := createdAt(np.Status.VMs[i], p.now()); at.After(joined) {
				joined = at
			}
		} else {
			arriving[c.kindOf(sizeOf(np, &np.Status.VMs[i]))]++
		}
	}
	for _, e := range old {
		if createdAt(e, p.now()).Before(joined) {
			lost++ // only this one failed: a later one works
			arriving[c.kindOf(sizeOf(np, &e))]--
		} else {
			if name := missing[e.Name]; name != "" {
				c.lacking = append(c.lacking, fmt.Sprintf("%s (%s)", e.Name, name))
			} else {
				c.stuck = append(c.stuck, e.Name)
			}
			stuck[c.kindOf(sizeOf(np, &e))]++
		}
	}
	c.coming = max(0, target(np)-len(c.ready)-lost)
	c.begun = min(c.coming, max(0, len(activeVMs(np.Status.VMs))-len(c.ready)-lost-len(c.stuck)-len(c.lacking)))
	c.full = p.outOfRoom(np) || p.failing(np) || c.broken()
	c.room = room(np, p.nodes)
	c.may = func(add []int) bool { return allowed(np, p.nodes, c.kinds, add) }
	c.divide(arriving, stuck)
	return c
}

// broken reports whether VMs of the pool don't become usable, and more of them wouldn't either.
func (c *candidate) broken() bool { return len(c.stuck)+len(c.lacking) > 0 }

// extendedOf returns the extended resources that the pool's nodes will offer.
func extendedOf(np *v1alpha1.VMNodePool) corev1.ResourceList {
	list := corev1.ResourceList{}
	if k := np.Spec.Kubernetes; k != nil {
		for name, n := range k.ExtendedResources {
			list[name] = *resource.NewQuantity(int64(n), resource.DecimalSI)
		}
	}
	return list
}

// lacks returns an extended resource that a node of the pool should offer and doesn't, or "". A
// device plugin offers them some time after the node is Ready.
func lacks(np *v1alpha1.VMNodePool, node *corev1.Node) corev1.ResourceName {
	want := extendedOf(np)
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if has := node.Status.Allocatable[name]; has.Cmp(want[name]) < 0 {
			return name
		}
	}
	return ""
}

// readySince returns since when a node has been Ready, or hasn't.
func readySince(node *corev1.Node) time.Time {
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.LastTransitionTime.Time
		}
	}
	return time.Time{}
}

// room returns how many VMs a node pool's limits allow beyond its target, on the Proxmox nodes
// that are online.
func room(np *v1alpha1.VMNodePool, nodes []proxmox.Resource) int {
	l := np.Spec.Limits
	if l == nil || l.MaxVMs == nil {
		return 0 // the API server doesn't accept this together with scaling
	}
	most := int64(*l.MaxVMs) - int64(target(np))
	var used v1alpha1.PoolResources
	if np.Status.Resources != nil {
		used = *np.Status.Resources
	}
	missing := int64(max(0, target(np)-len(activeVMs(np.Status.VMs)))) // counted, but not created yet
	if where := np.Spec.Placement; where.MaxVMsPerNode != nil {
		most = min(most, freePlaces(np, nodes)-missing)
	}
	if l.Cores != nil && np.Spec.VM.Cores > 0 {
		most = min(most, (int64(*l.Cores)-int64(used.Cores))/int64(np.Spec.VM.Cores)-missing)
	}
	if size := np.Spec.VM.Memory.Value(); l.Memory != nil && size > 0 {
		most = min(most, (l.Memory.Value()-used.Memory.Value())/size-missing)
	}
	return int(max(0, most))
}

// freePlaces returns how many more VMs maxVMsPerNode allows on the Proxmox nodes that are online.
func freePlaces(np *v1alpha1.VMNodePool, nodes []proxmox.Resource) int64 {
	where := np.Spec.Placement
	if where.MaxVMsPerNode == nil {
		return math.MaxInt64
	}
	free := int64(0)
	for _, n := range nodes {
		if online(nodes, n.Node) && !inMaintenance(np, n.Node) && (len(where.Nodes) == 0 || slices.Contains(where.Nodes, n.Node)) {
			free += max(0, int64(*where.MaxVMsPerNode)-int64(vmsOn(np, n.Node)))
		}
	}
	return free
}

// takers returns the kinds of VMs that each pod fits on, by their place among those of all pools.
// The pods that fit on none go to left.
func takers(pools []*candidate, pods []*corev1.Pod, volumes fit.Volumes, left map[*corev1.Pod]string) map[*corev1.Pod][]int {
	// Pods that must share a VM need a pool that takes them all, so each of them is looked up.
	all := slices.ContainsFunc(pods, fit.MustJoin)
	places := make(map[*corev1.Pod][]int, len(pods))
	for _, pod := range pods {
		in, why := takersOf(pools, pod, volumes, all)
		if len(in) == 0 {
			left[pod] = why
			continue
		}
		places[pod] = in
	}
	return places
}

// takersOf does that for one pod. Without all, it stops after the first pool that isn't full. The
// text says why there is none.
func takersOf(pools []*candidate, pod *corev1.Pod, volumes fit.Volumes, all bool) (in []int, _ string) {
	var why []string
	at := 0 // of the pool's first kind among all
	for _, c := range pools {
		no := "" // why not on the pool's largest VMs
		found := false
		for i, k := range c.kinds {
			err := k.offer.Shape.Judge(k.offer.Node, pod, volumes)
			switch {
			case err != nil:
				no = err.Error()
			case !c.takesMore(i):
				no = "its limits allow no more VMs"
			default:
				in, found = append(in, at+i), true
			}
		}
		at += len(c.kinds)
		if found && !all && !c.full {
			return in, ""
		}
		if !found {
			why = append(why, c.pool.Name+": "+no)
		}
	}
	if len(why) == 0 {
		return in, "no VMNodePool can add VMs now"
	}
	return in, list(why, "; ")
}

// withoutPlace returns the pods that don't fit on the pool's nodes as they are now. When a
// pod fits and waits all the same, the scheduler has a reason that the operator doesn't know,
// and another VM of the same kind wouldn't help either. These pods go to left.
func (p *pass) withoutPlace(ctx context.Context, c *candidate, pods []*corev1.Pod, volumes fit.Volumes, ties fit.Ties, left map[*corev1.Pod]string) ([]*corev1.Pod, error) {
	free, there := make([]*corev1.Node, len(c.ready)), make([][]corev1.Pod, len(c.ready))
	errs := make([]error, len(c.ready))
	inParallel(len(c.ready), func(i int) {
		var on corev1.PodList
		errs[i] = p.Reader.List(ctx, &on, client.MatchingFields{"spec.nodeName": c.ready[i].Name})
		free[i], there[i] = fit.Free(open(c.ready[i]), on.Items), on.Items
	})
	for i, err := range errs {
		if err != nil {
			return nil, fmt.Errorf("listing the pods on node %s: %w", c.ready[i].Name, err)
		}
	}
	var without, placed []*corev1.Pod
	for _, pod := range pods {
		i := -1
		for at, n := range free {
			if c.kinds[0].offer.Shape.Judge(n, pod, volumes) == nil && fit.Apart(pod, there[at]) == nil && ties.Spreads.Allow(pod, n) && ties.Groups.Allow(pod, there[at]) {
				i = at
				break
			}
		}
		if i < 0 {
			without = append(without, pod)
			continue
		}
		placed = append(placed, pod)
		left[pod] = fmt.Sprintf("there is room for it on node %s, so another VM wouldn't help; see what the scheduler says", free[i].Name)
	}
	without, dropped := ties.Groups.Keep(without, placed)
	for _, pod := range dropped {
		left[pod] = "there is room on a node for a pod that it must run next to, so another VM wouldn't help; see what the scheduler says"
	}
	return without, nil
}

// describeLeft adds the pods that no VM is added for to a message.
func describeLeft(left map[*corev1.Pod]string) string {
	if len(left) == 0 {
		return ""
	}
	why := make([]string, 0, len(left))
	for pod, reason := range left {
		why = append(why, fmt.Sprintf("%s/%s: %s", pod.Namespace, pod.Name, reason))
	}
	slices.Sort(why)
	return fmt.Sprintf("; no VM is added for %d other(s): %s", len(left), list(why, "; "))
}

// tell records an event on each pod that no VM is added for. Another one follows only when
// the reason has changed.
func (p *pass) tell(pending []*corev1.Pod, left map[*corev1.Pod]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := map[types.UID]told{} // without the pods that no longer wait
	events := 0
	for _, pod := range pending {
		last, known := p.told[pod.UID]
		if why, ok := left[pod]; ok && why != last.why && p.now().Sub(last.at) >= podEventPause && events < maxPodEvents {
			events++
			last, known = told{why: why, at: p.now()}, true
			record(p.Recorder, pod, normal, "NoVMAdded", "no VM is added for this pod: "+why)
		}
		if known {
			now[pod.UID] = last
		}
	}
	p.told = now
}

// podHandler starts a check of the node pools that scale when a pod can't be scheduled. All
// pods of the next podSettle share one check.
func (r *VMNodePoolReconciler) podHandler() handler.EventHandler {
	look := func(ctx context.Context, obj client.Object, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
		pod, ok := obj.(*corev1.Pod)
		if !ok {
			return
		}
		if _, waits := unschedulable(pod); !waits {
			return
		}
		var pools v1alpha1.VMNodePoolList
		if err := r.List(ctx, &pools); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "listing the VMNodePools for a pending pod")
			return
		}
		for i := range pools.Items {
			if scalesForPods(&pools.Items[i]) {
				q.AddAfter(reconcile.Request{NamespacedName: types.NamespacedName{Name: pools.Items[i].Name}}, podSettle)
			}
		}
	}
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			look(ctx, e.Object, q)
		},
		UpdateFunc: func(ctx context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			look(ctx, e.ObjectNew, q)
		},
	}
}
