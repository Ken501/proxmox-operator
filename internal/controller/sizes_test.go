package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/fit"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// severalSizes lets a pool of VMs with 2 cores and 2Gi grow from zero, also with larger ones.
func severalSizes(s *v1alpha1.VMNodePoolSpec) {
	s.Replicas = ptr(int32(0))
	s.Limits.MaxVMs = ptr(int32(6))
	s.Scaling.Sizes = []v1alpha1.VMSize{{Cores: 8, Memory: resource.MustParse("8Gi")}, {Cores: 4, Memory: resource.MustParse("4Gi")}}
}

// coresOf returns the cores of a pool's VMs, in the status and in Proxmox, the most first.
func coresOf(t *testing.T, pve *fakeProxmox, name string) string {
	t.Helper()
	var out []string
	np := getNodePool(t, name)
	for _, e := range np.Status.VMs {
		if got := pve.vms[int(e.VMID)].cfg["cores"]; got != fmt.Sprint(e.Cores) {
			t.Errorf("VM %s has %s cores in Proxmox and %d in the status", e.Name, got, e.Cores)
		}
		out = append(out, fmt.Sprint(e.Cores))
	}
	slices.Sort(out)
	slices.Reverse(out)
	return strings.Join(out, " ")
}

func TestSizes(t *testing.T) {
	const name = "sizes"
	pve, r := demandSetup(t, name, severalSizes)
	now := time.Now()
	r.Now = func() time.Time { return now }
	check := func(when, want string) {
		t.Helper()
		for range 5 {
			mustReconcile(t, r, name)
		}
		np := getNodePool(t, name)
		if got := coresOf(t, pve, name); got != want || int(np.Status.DesiredReplicas) != len(np.Status.VMs) || len(np.Status.PlannedVMs) != 0 {
			_, c := scaling(t, name)
			t.Fatalf("%s: cores = %q, want %q; %d wanted, planned %v; condition = %+v", when, got, want, np.Status.DesiredReplicas, np.Status.PlannedVMs, c)
		}
	}
	check("nothing waits", "")
	small := pending(t, name+"-small", 8, "700m", time.Minute)
	check("eight small pods share a large VM", "8")
	check("and still do in the next checks", "8")

	// The next one takes over while the VM is on its way.
	r = newNodePoolReconciler(pve)
	r.ScaleForPods, r.ResyncPeriod, r.Now = true, 5*time.Minute, func() time.Time { return now }
	check("after a takeover", "8")

	joinNodes(t, name, 0)
	node := nodeOf(t, name, 0)
	if node.Labels[cpuLabel] != "8" || node.Labels[memoryLabel] != "8192" {
		t.Errorf("labels = %v, want those of the large size", node.Labels)
	}
	removeNow(t, small...)
	podOn(t, node.Name, name+"-runs", requesting("7"))
	now = now.Add(5 * time.Minute)
	one := waitingPod(t, name+"-one", name, now.Add(-time.Minute), requesting("1500m"))
	check("one more pod gets a small VM", "8 2")
	if np := getNodePool(t, name); len(np.Status.SizeOffers) != 1 || np.Status.SizeOffers[0].Cores != 8 || np.Status.NodeOffer != nil {
		t.Errorf("sizeOffers = %+v, nodeOffer = %+v; want one of 8 cores", np.Status.SizeOffers, np.Status.NodeOffer)
	}
	removeNow(t, one)
}

// Limits hold for all sizes together, and replicas have the pool's own size.
func TestSizesLimits(t *testing.T) {
	const name = "sizes-limits"
	pve, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) {
		severalSizes(s)
		s.Replicas = ptr(int32(1))
		s.Limits.Cores = ptr(int32(12))
	})
	if got := coresOf(t, pve, name); got != "2" {
		t.Fatalf("cores = %q, want one replica with 2", got)
	}
	pods := pending(t, name, 3, "7", time.Minute)
	for range 5 {
		mustReconcile(t, r, name)
	}
	if got := coresOf(t, pve, name); got != "8 2" {
		t.Errorf("cores = %q, want one large VM within 12 cores", got)
	}
	if _, c := scaling(t, name); c.Reason != v1alpha1.ReasonLimitReached || !strings.Contains(c.Message, "2 of 3") {
		t.Errorf("condition = %+v, want 2 of 3 pods without a VM", c)
	}
	removeNow(t, pods...)
}

// A size that no Proxmox node has room for is left out while others fit.
func TestSizesWithoutRoom(t *testing.T) {
	const name = "sizes-room"
	forgetVMs(t) // they count as used memory
	pve, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) {
		severalSizes(s)
		s.Placement.MinFreeMemory = ptr(resource.MustParse("0"))
	})
	for i := range pve.nodes {
		pve.nodes[i].MaxMem, pve.nodes[i].Mem = 16<<30, 11<<30 // 5 GiB are free
	}
	pods := pending(t, name, 4, "1500m", time.Minute)
	for range 5 {
		mustReconcile(t, r, name)
	}
	if got := coresOf(t, pve, name); strings.Contains(got, "8") || got == "" {
		t.Errorf("cores = %q, want only sizes that fit", got)
	}
	large := pending(t, name+"-large", 1, "7", time.Minute)
	for range 3 {
		mustReconcile(t, r, name)
	}
	if _, c := scaling(t, name); !strings.Contains(c.Message, "no Proxmox node has room for a VM of a size that it fits on now") {
		t.Errorf("condition = %+v, want why the large pod waits", c)
	}
	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
	if err != nil || result.RequeueAfter > demandRequeue {
		t.Errorf("the next check is in %s (%v), want one soon", result.RequeueAfter, err)
	}
	pve.nodes[0].Mem = 0
	for range 5 {
		mustReconcile(t, r, name)
	}
	if got := coresOf(t, pve, name); !strings.HasPrefix(got, "8") {
		t.Errorf("cores = %q, want a large VM once there is room", got)
	}
	removeNow(t, append(pods, large...)...)
}

// A pod can ask for a minimum of cores, and a plan that hasn't begun follows the pods.
func TestSizesPlan(t *testing.T) {
	const name = "sizes-plan"
	pve, r := demandSetup(t, name, severalSizes)
	r.MaxNewVMs = 1
	pve.instantClone = false
	ask := func(p *corev1.Pod) {
		requesting("7")(p)
		p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
			MatchExpressions: []corev1.NodeSelectorRequirement{{Key: cpuLabel, Operator: corev1.NodeSelectorOpGt, Values: []string{"4"}}},
		}}}}}
	}
	a, b := waiting(t, name+"-a", ask), waiting(t, name+"-b", ask)
	mustReconcile(t, r, name)
	np := getNodePool(t, name)
	if plan := np.Status.PlannedVMs; len(np.Status.VMs) != 1 || np.Status.VMs[0].Cores != 8 || np.Status.DesiredReplicas != 2 || len(plan) != 1 || plan[0].Cores != 8 || plan[0].Count != 1 {
		t.Fatalf("VMs = %+v, planned %+v; want one VM of 8 cores and another one planned", np.Status.VMs, plan)
	}
	// The other pod is replaced by a small one before its VM is created.
	removeNow(t, b)
	c := waiting(t, name+"-c", requesting("1500m"))
	mustReconcile(t, r, name)
	np = getNodePool(t, name)
	if plan := np.Status.PlannedVMs; len(plan) != 1 || plan[0].Cores != 2 || np.Status.DesiredReplicas != 2 {
		t.Errorf("planned %+v, %d wanted; want a VM of 2 cores instead", plan, np.Status.DesiredReplicas)
	}
	removeNow(t, a, c)
	mustReconcile(t, r, name)
	if np = getNodePool(t, name); len(np.Status.PlannedVMs) != 0 || np.Status.DesiredReplicas != 1 {
		t.Errorf("planned %+v, %d wanted; want none without pods", np.Status.PlannedVMs, np.Status.DesiredReplicas)
	}
}

// sizesPool is a pool of VMs with 2 cores and 2Gi, or 4 and 8 of both, that isn't stored.
func sizesPool(mutate func(*v1alpha1.VMNodePool)) (*pass, *candidate) {
	np := validVMNodePool("sizes-unit", "none")
	np.Spec.VM.Cores, np.Spec.VM.Memory = 2, resource.MustParse("2Gi")
	np.Spec.Limits, np.Spec.Scaling = &v1alpha1.Limits{}, &v1alpha1.Scaling{PendingPods: true}
	severalSizes(&np.Spec)
	if mutate != nil {
		mutate(np)
	}
	c := &candidate{pool: np}
	for _, size := range sizesOf(np) {
		shape := fit.Shape{Cores: size.cores, Memory: *size.memory(), Labels: vmLabels(np, v1alpha1.VMStatus{}, size)}
		c.kinds = append(c.kinds, kind{size: size, offer: fit.Offer{Shape: shape, Node: shape.Node()}})
	}
	return &pass{nodePool: np}, c
}

func TestSizesAllowed(t *testing.T) {
	nodes := []proxmox.Resource{{Node: "pve1", Type: "node", Status: "online"}}
	for name, tt := range map[string]struct {
		change func(*v1alpha1.VMNodePool)
		add    []int
		want   bool
	}{
		"six VMs":                    {nil, []int{4, 1, 1}, true},
		"seven VMs":                  {nil, []int{5, 1, 1}, false},
		"all memory":                 {func(np *v1alpha1.VMNodePool) { np.Spec.Limits.Memory = ptr(resource.MustParse("10Gi")) }, []int{1, 0, 1}, true},
		"too much memory":            {func(np *v1alpha1.VMNodePool) { np.Spec.Limits.Memory = ptr(resource.MustParse("10Gi")) }, []int{0, 1, 1}, false},
		"all cores":                  {func(np *v1alpha1.VMNodePool) { np.Spec.Limits.Cores = ptr(int32(10)) }, []int{1, 0, 1}, true},
		"too many cores":             {func(np *v1alpha1.VMNodePool) { np.Spec.Limits.Cores = ptr(int32(10)) }, []int{0, 1, 1}, false},
		"enough places":              {func(np *v1alpha1.VMNodePool) { np.Spec.Placement.MaxVMsPerNode = ptr(int32(2)) }, []int{1, 1, 0}, true},
		"too few places":             {func(np *v1alpha1.VMNodePool) { np.Spec.Placement.MaxVMsPerNode = ptr(int32(2)) }, []int{1, 1, 1}, false},
		"with the replicas":          {func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = ptr(int32(2)) }, []int{4, 0, 0}, true},
		"too many with the replicas": {func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = ptr(int32(2)) }, []int{5, 0, 0}, false},
		"memory of the replicas": {func(np *v1alpha1.VMNodePool) {
			np.Spec.Replicas, np.Spec.Limits.Memory = ptr(int32(2)), ptr(resource.MustParse("10Gi"))
		}, []int{0, 0, 1}, false},
	} {
		_, c := sizesPool(tt.change)
		if got := allowed(c.pool, nodes, c.kinds, tt.add); got != tt.want {
			t.Errorf("%s: allowed = %v", name, got)
		}
	}
}

func TestSizesOnTheirWay(t *testing.T) {
	_, c := sizesPool(func(np *v1alpha1.VMNodePool) {
		np.Spec.Replicas = ptr(int32(3))
		np.Status.VMs = []v1alpha1.VMStatus{{Name: "a", Phase: v1alpha1.VMPhaseReady}}
	})
	c.divide([]int{0, 1, 2}, []int{0, 0, 1})
	var got []int
	for _, k := range c.kinds {
		got = append(got, k.coming, k.begun)
	}
	if want := []int{2, 0, 1, 1, 2, 1}; !slices.Equal(got, want) { // two replicas are missing, one large VM is stuck
		t.Errorf("coming and begun = %v, want %v", got, want)
	}
	for size, want := range map[vmSize]int{{2, 2048}: 0, {4, 4096}: 1, {8, 8192}: 2, {6, 6144}: 1, {16, 4096}: 1, {1, 512}: 0} {
		if got := c.kindOf(size); got != want {
			t.Errorf("kindOf(%s) = %d, want %d", size, got, want)
		}
	}
}

func TestSizesPlanChanges(t *testing.T) {
	plan := func(np *v1alpha1.VMNodePool) {
		np.Status.DesiredReplicas = 3
		np.Status.PlannedVMs = []v1alpha1.PlannedVMs{
			{VMSize: v1alpha1.VMSize{Cores: 6, Memory: resource.MustParse("6Gi")}, Count: 1}, // no longer in sizes
			{VMSize: v1alpha1.VMSize{Cores: 8, Memory: resource.MustParse("8Gi")}, Count: 2},
		}
	}
	p, _ := sizesPool(plan)
	p.trimPlan()
	if got := p.nodePool.Status.PlannedVMs; len(got) != 1 || got[0].Cores != 8 || got[0].Count != 2 {
		t.Errorf("planned = %+v, want only the size that the pool has", got)
	}
	for range 2 {
		size, ok := p.nextSize()
		if !ok || size.cores != 8 {
			t.Fatalf("next = %s, %v", size, ok)
		}
		p.takePlanned(size)
	}
	if size, ok := p.nextSize(); ok {
		t.Errorf("next = %s, want none that isn't planned", size)
	}
	p.nodePool.Spec.Replicas = ptr(int32(1))
	if size, ok := p.nextSize(); !ok || size.cores != 2 {
		t.Errorf("next = %s, %v; want a replica", size, ok)
	}
	p, _ = sizesPool(func(np *v1alpha1.VMNodePool) {
		plan(np)
		np.Spec.Scaling.PendingPods = false
	})
	p.trimPlan()
	if got := p.nodePool.Status.PlannedVMs; len(got) != 0 {
		t.Errorf("planned = %+v without scaling", got)
	}
}

// An empty node is judged by its own size, and what nodes offered is kept for each size.
func TestSizesOfNodes(t *testing.T) {
	p, c := sizesPool(nil)
	pod := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{}}}}
	requesting("6")(pod)
	node := func(size vmSize, memory string) corev1.Node {
		return corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Labels: vmLabels(p.nodePool, v1alpha1.VMStatus{}, size)},
			Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{corev1.ResourceCPU: *resource.NewQuantity(int64(size.cores), resource.DecimalSI), corev1.ResourceMemory: resource.MustParse(memory)},
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
		}
	}
	small, large := node(vmSize{2, 2048}, "1500Mi"), node(vmSize{8, 8192}, "7Gi")
	if c.emptyTakes(&small, pod, nil) || !c.emptyTakes(&large, pod, nil) {
		t.Error("a pod of 6 cores must fit on the empty large node only")
	}
	p.learnOffers([]corev1.Node{small, large})
	p.learnOffers(nil)
	if got := offerOf(p.nodePool, vmSize{2, 2048}); got.Memory().String() != "1500Mi" {
		t.Errorf("the small size offers %v", got)
	}
	if got := offerOf(p.nodePool, vmSize{8, 8192}); got.Memory().String() != "7Gi" {
		t.Errorf("the large size offers %v", got)
	}
	if got := offerOf(p.nodePool, vmSize{4, 4096}); got != nil {
		t.Errorf("the size without nodes offers %v", got)
	}
}

// When the room runs out while VMs are created, the next check takes sizes that still fit.
func TestSizesRoomRunsOut(t *testing.T) {
	const name = "sizes-less"
	forgetVMs(t) // they count as used memory
	pve, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) {
		severalSizes(s)
		s.Placement.MinFreeMemory = ptr(resource.MustParse("0"))
	})
	for i := range pve.nodes {
		pve.nodes[i].MaxMem, pve.nodes[i].Mem = 32<<30, 32<<30
	}
	pve.nodes[0].Mem = 19 << 30 // 13 GiB are free: one large VM and two small ones
	pods := pending(t, name, 14, "900m", time.Minute)
	mustReconcile(t, r, name)
	if vms := getNodePool(t, name).Status.VMs; len(vms) != 1 || vms[0].Cores != 8 {
		_, c := scaling(t, name)
		t.Fatalf("cores = %d, planned %+v, want one large VM first; condition = %+v", vms[0].Cores, getNodePool(t, name).Status.PlannedVMs, c)
	}
	if got := meta.FindStatusCondition(getNodePool(t, name).Status.Conditions, v1alpha1.ConditionOutOfRoom); got != nil {
		t.Errorf("outOfRoom = %v while a smaller size fits", got)
	}
	for range 4 {
		mustReconcile(t, r, name)
	}
	if got := coresOf(t, pve, name); got != "8 2 2" {
		t.Errorf("cores = %q, want small ones in the room that is left", got)
	}
	removeNow(t, pods...)
}

// While a pod has just begun to wait, no planned VM is given up.
func TestSizesPatience(t *testing.T) {
	const name = "sizes-patience"
	pve, r := demandSetup(t, name, severalSizes)
	now := time.Now().Add(time.Minute)
	r.Now, r.MaxNewVMs = func() time.Time { return now }, 1
	pve.instantClone = false
	a := waitingPod(t, name+"-a", name, now.Add(-time.Minute), requesting("7"))
	b := waitingPod(t, name+"-b", name, now.Add(-time.Minute), requesting("7"))
	mustReconcile(t, r, name)
	if np := getNodePool(t, name); np.Status.DesiredReplicas != 2 || len(np.Status.PlannedVMs) != 1 {
		t.Fatalf("%d wanted, planned %+v", np.Status.DesiredReplicas, np.Status.PlannedVMs)
	}
	removeNow(t, b)
	c := waitingPod(t, name+"-c", name, now, requesting("7"))
	mustReconcile(t, r, name)
	if np := getNodePool(t, name); np.Status.DesiredReplicas != 2 || len(np.Status.PlannedVMs) != 1 {
		t.Errorf("%d wanted, planned %+v; want the plan kept while a pod settles", np.Status.DesiredReplicas, np.Status.PlannedVMs)
	}
	removeNow(t, a, c)
}

// offers gives a node what a VM of its size has.
func offers(t *testing.T, node *corev1.Node) {
	t.Helper()
	node.Status.Allocatable = corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse(node.Labels[cpuLabel]), corev1.ResourceMemory: resource.MustParse(node.Labels[memoryLabel] + "Mi"), corev1.ResourcePods: resource.MustParse("110"),
	}
	node.Status.Capacity = node.Status.Allocatable
	if err := k8sClient.Status().Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
}

// A pod whose new VMs are always taken by others doesn't get one after another.
func TestSizesTried(t *testing.T) {
	const name = "sizes-tried"
	_, r, pass := emptySetup(t, name, 1, 1, func(s *v1alpha1.VMNodePoolSpec) {
		severalSizes(s)
		s.Limits.MaxVMs = ptr(int32(20))
	})
	pod := waitingPod(t, name+"-pod", name, r.Now().Add(-time.Minute), requesting("7"))
	defer removeNow(t, pod)
	taken := map[string]bool{}
	n := live(t, name, 9, pass, func(node *corev1.Node) {
		if !taken[node.Name] {
			taken[node.Name] = true
			offers(t, node)
			podOn(t, node.Name, name+"-"+node.Name, requesting("7"))
		}
	})
	if n != 3 { // the first small one, one for the pod, and another one after five minutes
		t.Errorf("%d VMs in nine minutes", n)
	}
}

func TestSizesInvalid(t *testing.T) {
	const name = "sizes-invalid"
	_, r := demandSetup(t, name, func(s *v1alpha1.VMNodePoolSpec) {
		severalSizes(s)
		s.Scaling.Sizes[1].Memory = resource.MustParse("4100M")
	})
	mustReconcile(t, r, name)
	np := getNodePool(t, name)
	if c := meta.FindStatusCondition(np.Status.Conditions, v1alpha1.ConditionReady); c == nil || !strings.Contains(c.Message, "scaling.sizes[1].memory 4100M is not a whole number of MiB") {
		t.Errorf("Ready = %+v", c)
	}
}
