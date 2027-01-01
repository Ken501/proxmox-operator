package controller

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// replacing is a node pool of n VMs with a Kubernetes node each, and the world around it.
type replacing struct {
	t       *testing.T
	name    string
	n       int
	pve     *fakeProxmox
	r       *VMNodePoolReconciler
	now     time.Time
	joins   bool     // new VMs get a node
	first   []string // names: Proxmox gives VMIDs again
	most    int      // VMs at the same time
	fewest  int      // VMs that can take pods
	kubelet string   // the version that new nodes have
}

// withoutNodes is the pool whose VMs don't join Kubernetes.
const withoutNodes = "replace-nonodes"

func startReplacing(t *testing.T, name string, n int32, mutate func(*v1alpha1.VMNodePoolSpec)) *replacing {
	t.Helper()
	pve := newFakeProxmox()
	pve.instantClone = true
	s := &replacing{t: t, name: name, n: int(n), pve: pve, r: newNodePoolReconciler(pve), now: time.Now().Truncate(time.Second), joins: name != withoutNodes, kubelet: "1.36.0"}
	s.r.Now = func() time.Time { return s.now }
	s.r.DrainTimeout, s.r.ResyncPeriod = DefaultDrainTimeout, 10*time.Minute
	cic := readyConfig(t, pve, name+"-config", nil)
	np := validVMNodePool(name, cic.Name)
	np.Spec.Replicas = ptr(n)
	np.Spec.Disruption.Outdated = v1alpha1.OutdatedReplace
	if mutate != nil {
		mutate(&np.Spec)
	}
	create(t, np)
	for range 8 {
		s.pass()
	}
	for _, e := range getNodePool(t, name).Status.VMs {
		s.first = append(s.first, e.Name)
	}
	if len(s.first) != s.n || s.usable() != s.n {
		t.Fatalf("%d VMs, %d usable, want %d", len(s.first), s.usable(), s.n)
	}
	s.most, s.fewest = s.n, s.n
	return s
}

// pass is half a minute: a pass of the operator, and what kubelets do.
func (s *replacing) pass() {
	s.t.Helper()
	s.now = s.now.Add(30 * time.Second)
	mustReconcile(s.t, s.r, s.name)
	stopPods(s.t, s.name+"-")
	np := getNodePool(s.t, s.name)
	for _, e := range np.Status.VMs {
		if !s.joins || e.Phase != v1alpha1.VMPhaseReady || !nodeGone(s.t, e.Name) {
			continue
		}
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: e.Name, Labels: map[string]string{nodePoolLabel: s.name}}}
		if k := np.Spec.Kubernetes; k != nil {
			maps.Copy(node.Labels, k.Labels)
		}
		create(s.t, node)
		node.Spec.Taints = nil // which a cluster does once the node is Ready
		if err := k8sClient.Update(context.Background(), node); err != nil {
			s.t.Fatal(err)
		}
		node.Status.NodeInfo.KubeletVersion = "v" + s.kubelet
		room := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2"), corev1.ResourceMemory: resource.MustParse("2Gi"), corev1.ResourcePods: resource.MustParse("110")}
		node.Status.Allocatable, node.Status.Capacity = room, room
		node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(s.now)}}
		if err := k8sClient.Status().Update(context.Background(), node); err != nil {
			s.t.Fatal(err)
		}
	}
	s.most, s.fewest = max(s.most, len(np.Status.VMs)), min(s.fewest, s.usable())
}

// usable returns how many VMs are Ready with a node that takes pods, or without one.
func (s *replacing) usable() (n int) {
	s.t.Helper()
	for _, e := range getNodePool(s.t, s.name).Status.VMs {
		var node corev1.Node
		err := k8sClient.Get(context.Background(), client.ObjectKey{Name: e.Name}, &node)
		if e.Phase == v1alpha1.VMPhaseReady && (err != nil && !s.joins || err == nil && !node.Spec.Unschedulable) {
			n++
		}
	}
	return n
}

// change makes all VMs outdated.
func (s *replacing) change() {
	s.t.Helper()
	np := getNodePool(s.t, s.name)
	np.Spec.VM.CPUType = "x86-64-v3"
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		s.t.Fatal(err)
	}
}

// left returns how many of the first VMs are still there.
func (s *replacing) left() (n int) {
	for _, e := range getNodePool(s.t, s.name).Status.VMs {
		if slices.Contains(s.first, e.Name) {
			n++
		}
	}
	return n
}

func (s *replacing) says() string {
	c := meta.FindStatusCondition(getNodePool(s.t, s.name).Status.Conditions, v1alpha1.ConditionReplacing)
	if c == nil {
		return ""
	}
	return string(c.Status) + " " + c.Reason + ": " + c.Message
}

func (s *replacing) passes(n int) {
	s.t.Helper()
	for range n {
		s.pass()
	}
}

func (s *replacing) until(what string, done func() bool) {
	s.t.Helper()
	for range 80 {
		if done() {
			return
		}
		s.pass()
	}
	s.t.Fatalf("not %s after 40 minutes; the condition: %s; status: %+v", what, s.says(), getNodePool(s.t, s.name).Status)
}

func (s *replacing) finished() bool {
	np := getNodePool(s.t, s.name)
	return s.left() == 0 && len(np.Status.VMs) == s.n && np.Status.ExtraVMs == 0 && np.Status.OutdatedVMs == 0
}

// All VMs are replaced, one after the other, and there are never fewer than the pool should have.
func TestReplaceOutdated(t *testing.T) {
	s := startReplacing(t, "replace", 3, nil)
	for i, e := range getNodePool(t, s.name).Status.VMs {
		podOn(t, e.Name, s.name+"-"+string(rune('a'+i)), owned("500m", nil))
	}
	s.passes(3)
	if s.left() != 3 || s.most != 3 || !strings.HasPrefix(s.says(), "False UpToDate") {
		t.Fatalf("%d of the first VMs, at most %d, %s; want nothing to happen", s.left(), s.most, s.says())
	}
	node := nodeOf(t, s.name, 0)
	node.Spec.Taints = append(node.Spec.Taints, corev1.Taint{Key: "example.com/own", Effect: corev1.TaintEffectPreferNoSchedule})
	update(t, node)
	s.change()
	s.pass()
	if taints := nodeOf(t, s.name, 0).Spec.Taints; avoidedNodes(t, s.name) != 3 || len(taints) != 2 {
		t.Errorf("%d nodes are avoided, want 3; the first has the taints %v, want its own too", avoidedNodes(t, s.name), taints)
	}
	s.until("begun", func() bool { return s.left() == 2 })
	s.pass()
	for i, e := range getNodePool(t, s.name).Status.VMs {
		if !nodeGone(t, e.Name) && avoided(nodeOf(t, s.name, i)) != (len(e.Outdated) > 0) {
			t.Errorf("node %s of a VM that is outdated %v has the taints %v", e.Name, e.Outdated, nodeOf(t, s.name, i).Spec.Taints)
		}
	}
	s.until("replaced", s.finished)
	s.passes(3)
	if s.most != 4 || s.fewest < 3 || !s.finished() {
		t.Errorf("at most %d VMs, at least %d usable, want 4 and 3; %s", s.most, s.fewest, s.says())
	}
}

// Whatever keeps the new VM from working, all old ones stay.
func TestReplaceOutdatedStops(t *testing.T) {
	for name, tt := range map[string]struct {
		breaks func(s *replacing)
		spec   func(*v1alpha1.VMNodePoolSpec)
		most   int
		says   string
		fixed  func(s *replacing)
	}{
		"never-joins": {breaks: func(s *replacing) { s.joins = false }, most: 3, says: "isn't Ready", fixed: func(s *replacing) { s.joins = true }},
		"never-boots": {breaks: func(s *replacing) { s.pve.agentErr = errors.New("no agent") }, most: 3, says: "isn't Ready", fixed: func(s *replacing) { s.pve.agentErr = nil }},
		"clone-fails": {breaks: func(s *replacing) { s.pve.cloneErr = errors.New("no space") }, most: 3, says: "VM(s) to replace", fixed: func(s *replacing) { s.pve.cloneErr = nil }},
		"limit":       {spec: func(s *v1alpha1.VMNodePoolSpec) { s.Limits = &v1alpha1.Limits{MaxVMs: ptr(int32(2))} }, most: 2, says: "limits.maxVMs 2 reached"},
		"budget":      {spec: func(s *v1alpha1.VMNodePoolSpec) { s.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0"}} }, most: 2, says: "disruption.budgets"},
		"other-budget": {spec: func(s *v1alpha1.VMNodePoolSpec) {
			s.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0", Reasons: []v1alpha1.DisruptionReason{v1alpha1.DisruptionOutdated}}}
		}, most: 2, says: "disruption.budgets"},
		"keep":    {spec: func(s *v1alpha1.VMNodePoolSpec) { s.Disruption.Outdated = v1alpha1.OutdatedKeep }, most: 2},
		"default": {spec: func(s *v1alpha1.VMNodePoolSpec) { s.Disruption.Outdated = "" }, most: 2},
	} {
		t.Run(name, func(t *testing.T) {
			s := startReplacing(t, "replace-"+name, 2, tt.spec)
			if tt.breaks != nil {
				s.pve.mu.Lock()
				tt.breaks(s)
				s.pve.mu.Unlock()
			}
			s.change()
			for range 30 {
				s.now = s.now.Add(30 * time.Second)
				_ = reconcileOnce(t, s.r, s.name) // it may report the failure
				if s.left() != 2 {
					t.Fatalf("only %d old VMs left; %s", s.left(), s.says())
				}
				s.most = max(s.most, len(getNodePool(t, s.name).Status.VMs))
			}
			if s.most > tt.most || !strings.Contains(s.says(), tt.says) || tt.says == "" && s.says() != "" {
				t.Errorf("at most %d VMs, want %d; says %q, want %q", s.most, tt.most, s.says(), tt.says)
			}
			if tt.fixed != nil {
				s.pve.mu.Lock()
				tt.fixed(s)
				s.pve.mu.Unlock()
				s.until("replaced", s.finished)
			}
		})
	}
}

// While no pod may leave the only outdated VM, no new one is created that would stand idle.
func TestReplaceOutdatedNoIdleVM(t *testing.T) {
	s := startReplacing(t, "replace-idle", 1, nil)
	podOn(t, s.first[0], s.name+"-a", owned("100m", func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	}))
	s.change()
	s.passes(40)
	if s.most != 1 || s.left() != 1 || !strings.Contains(s.says(), "tmp would be deleted, which disruption.deleteEmptyDirData allows") {
		t.Fatalf("up to %d VMs, %d of the first, says %q", s.most, s.left(), s.says())
	}
	s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.Disruption.DeleteEmptyDirData = true })
	s.until("replaced", s.finished)
}

// The same with a pod that a PodDisruptionBudget holds.
func TestReplaceOutdatedNoIdleVMForBudget(t *testing.T) {
	s := startReplacing(t, "replace-held", 1, nil)
	budget := heldByBudget(t, podOn(t, s.first[0], s.name+"-a", owned("100m", nil)))
	s.change()
	s.passes(40)
	if s.most != 1 || s.left() != 1 || !strings.Contains(s.says(), "a PodDisruptionBudget holds pod default/"+s.name+"-a") {
		t.Fatalf("up to %d VMs, %d of the first, says %q", s.most, s.left(), s.says())
	}
	removeBudget(t, budget)
	s.until("replaced", s.finished)
}

// tiedVolume creates a volume that only nodes with a label can use, and its bound claim.
func tiedVolume(t *testing.T, name, key, value string) {
	t.Helper()
	createForTest(t, &corev1.PersistentVolume{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.PersistentVolumeSpec{
		AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, Capacity: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
		PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "csi.example.com", VolumeHandle: name}},
		NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{
			{Key: key, Operator: corev1.NodeSelectorOpIn, Values: []string{value}},
		}}}}},
	}})
	claimOf(t, name, nil, func(c *corev1.PersistentVolumeClaim) { c.Spec.VolumeName = name })
	var claim corev1.PersistentVolumeClaim
	if err := k8sClient.Get(context.Background(), client.ObjectKey{Namespace: testNamespace, Name: name}, &claim); err != nil {
		t.Fatal(err)
	}
	claim.Status.Phase = corev1.ClaimBound
	if err := k8sClient.Status().Update(context.Background(), &claim); err != nil {
		t.Fatal(err)
	}
}

// The same with pods that couldn't run on the new VM either. Those that could are moved.
func TestReplaceOutdatedNoIdleVMForPods(t *testing.T) {
	for name, tt := range map[string]struct {
		key, value string // what the pod's volume wants of its node; value "" stands for the node's name
		cpu        string
		cores      int32 // that VMs have from now on
		goes       bool
	}{
		"local":   {key: corev1.LabelHostname, cpu: "100m", cores: 2},
		"smaller": {cpu: "1500m", cores: 1},
		"small":   {cpu: "500m", cores: 1, goes: true},
		"zone":    {key: "zone", value: "a", cpu: "100m", cores: 2, goes: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := startReplacing(t, "replace-tied-"+name, 1, func(spec *v1alpha1.VMNodePoolSpec) {
				spec.Kubernetes = &v1alpha1.KubernetesNode{Labels: map[string]string{"zone": "a"}}
			})
			if tt.key != "" {
				tiedVolume(t, s.name, tt.key, cmp.Or(tt.value, s.first[0]))
			}
			podOn(t, s.first[0], s.name+"-a", owned(tt.cpu, func(p *corev1.Pod) {
				if tt.key != "" {
					using(s.name)(p)
				}
			}))
			s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.VM.Cores = tt.cores })
			s.change()
			if tt.goes {
				s.until("replaced", s.finished)
				return
			}
			s.passes(40)
			if s.most != 1 || s.left() != 1 || !strings.Contains(s.says(), "-a has no room on another node") {
				t.Errorf("up to %d VMs, %d of the first, says %q", s.most, s.left(), s.says())
			}
		})
	}
}

// The new VM is for the one that can go, not for the oldest.
func TestReplaceOutdatedBesideBudget(t *testing.T) {
	s := startReplacing(t, "replace-beside", 2, nil)
	heldByBudget(t, podOn(t, s.first[0], s.name+"-a", owned("100m", nil)))
	s.change()
	s.until("half replaced", func() bool { return s.left() == 1 })
	s.passes(40)
	if np := getNodePool(t, s.name); s.left() != 1 || len(np.Status.VMs) != 2 {
		t.Errorf("%d VMs, %d of the first; want 2 and 1: %s", len(np.Status.VMs), s.left(), s.says())
	}
}

// When the pods can no longer leave once the new VM is there, it goes again after a while, and never
// the old one. One that runs pods by then stays.
func TestReplaceOutdatedStopped(t *testing.T) {
	cordon := func(node string, on bool) {
		n := getNode(t, node)
		n.Spec.Unschedulable = on
		update(t, n)
	}
	for name, tt := range map[string]struct {
		stop     func(s *replacing, pod *corev1.Pod) (goOn func())
		used     bool // the new VM runs a pod
		cordoned int
	}{
		"budget": {stop: func(_ *replacing, pod *corev1.Pod) func() {
			budget := heldByBudget(t, pod)
			return func() { removeBudget(t, budget) }
		}},
		"used": {used: true, stop: func(_ *replacing, pod *corev1.Pod) func() {
			budget := heldByBudget(t, pod)
			return func() { removeBudget(t, budget) }
		}},
		"cordoned": {cordoned: 1, stop: func(s *replacing, _ *corev1.Pod) func() {
			cordon(s.first[0], true)
			return func() { cordon(s.first[0], false) }
		}},
		"protected": {stop: func(_ *replacing, pod *corev1.Pod) func() {
			pod.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"}
			update(t, pod)
			return func() {
				pod.Annotations = nil
				update(t, pod)
			}
		}},
		"closed": {stop: func(s *replacing, _ *corev1.Pod) func() {
			s.edit(func(spec *v1alpha1.VMNodePoolSpec) {
				spec.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "0"}}
			})
			return func() { s.edit(func(spec *v1alpha1.VMNodePoolSpec) { spec.Disruption.Budgets = nil }) }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := startReplacing(t, "replace-stop-"+name, 1, nil)
			pod := podOn(t, s.first[0], s.name+"-a", owned("100m", func(p *corev1.Pod) { p.Labels = map[string]string{"app": s.name} }))
			s.change()
			s.until("a new VM", func() bool {
				vms := getNodePool(t, s.name).Status.VMs
				return len(vms) == 2 && vms[0].Phase == v1alpha1.VMPhaseReady && vms[1].Phase == v1alpha1.VMPhaseReady
			})
			goOn := tt.stop(s, pod)
			want := 1
			if tt.used {
				want = 2
				s.passes(1)
				vms := getNodePool(t, s.name).Status.VMs
				other := vms[0].Name
				if other == s.first[0] {
					other = vms[1].Name
				}
				podOn(t, other, s.name+"-b", owned("100m", nil))
			}
			s.passes(40)
			vms := getNodePool(t, s.name).Status.VMs
			if s.left() != 1 || len(vms) != want || podGone(t, pod) || cordonedNodes(t, s.name) != tt.cordoned {
				t.Fatalf("%d VMs, %d of the first, pod gone: %v, %d nodes cordoned; want %d, 1, false, %d: %s", len(vms), s.left(), podGone(t, pod), cordonedNodes(t, s.name), want, tt.cordoned, s.says())
			}
			if s.most != 2 {
				t.Errorf("%d VMs at once, want 2", s.most)
			}
			goOn()
			s.until("replaced", s.finished)
		})
	}
}

// A pod that comes back to the cordoned node, because it tolerates that, is evicted once and then goes
// with the VM.
func TestReplaceOutdatedPodComesBack(t *testing.T) {
	s := startReplacing(t, "replace-returns", 1, nil)
	s.r.DrainTimeout = time.Hour
	again := func(suffix string) *corev1.Pod {
		return podOn(t, s.first[0], s.name+suffix, owned("100m", func(p *corev1.Pod) { p.Spec.Tolerations = everything }))
	}
	pod := again("-a")
	s.change()
	s.until("evicted", func() bool { return podGone(t, pod) })
	if s.left() != 1 {
		t.Fatal("the VM was deleted together with the pod")
	}
	node := getNode(t, s.first[0]) // the test's clock is ahead of the one that pods are created by
	node.Annotations[replacingAnnotation] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	update(t, node)
	pod = again("-b")
	for range 20 {
		s.pass()
		if s.left() == 1 && podGone(t, pod) {
			t.Fatal("the pod that came back was evicted again")
		}
	}
	s.until("replaced", s.finished)
}

func removeBudget(t *testing.T, budget *policyv1.PodDisruptionBudget) {
	t.Helper()
	if err := k8sClient.Delete(context.Background(), budget); err != nil {
		t.Fatal(err)
	}
}

// heldByBudget lets no pod like this one be evicted.
func heldByBudget(t *testing.T, pod *corev1.Pod) *policyv1.PodDisruptionBudget {
	t.Helper()
	pod.Status.Phase = corev1.PodRunning // one that isn't Ready may go in spite of a budget
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if err := k8sClient.Status().Update(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	pdb := &policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Namespace: pod.Namespace, Name: pod.Name}, Spec: policyv1.PodDisruptionBudgetSpec{MaxUnavailable: ptr(intstr.FromInt32(0)), Selector: &metav1.LabelSelector{MatchLabels: pod.Labels}}}
	create(t, pdb)
	pdb.Status.ObservedGeneration = pdb.Generation
	if err := k8sClient.Status().Update(context.Background(), pdb); err != nil {
		t.Fatal(err)
	}
	return pdb
}

// Pods that must not be moved keep their node; the others are replaced.
func TestReplaceOutdatedPodsStay(t *testing.T) {
	for name, tt := range map[string]struct {
		pod  func(*corev1.Pod)
		says string
	}{
		"bare":    {requesting("100m"), "nothing would create it again"},
		"protect": {owned("100m", func(p *corev1.Pod) { p.Annotations = map[string]string{v1alpha1.DoNotDisruptAnnotation: "true"} }), v1alpha1.DoNotDisruptAnnotation},
		"data": {owned("100m", func(p *corev1.Pod) {
			p.Spec.Volumes = []corev1.Volume{{Name: "scratch", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
		}), "disruption.deleteEmptyDirData allows"},
		"big": {owned("3", nil), "no room on another node"},
		"pdb": {owned("100m", nil), "a PodDisruptionBudget holds"},
	} {
		t.Run(name, func(t *testing.T) {
			s := startReplacing(t, "replace-pod-"+name, 2, nil)
			keeps := getNodePool(t, s.name).Status.VMs[0]
			pod := podOn(t, keeps.Name, s.name+"-a", tt.pod)
			if name == "pdb" {
				heldByBudget(t, pod)
			}
			s.change()
			s.until("half replaced", func() bool { return s.left() == 1 })
			s.passes(20)
			np := getNodePool(t, s.name)
			if !slices.ContainsFunc(np.Status.VMs, func(e v1alpha1.VMStatus) bool { return e.Name == keeps.Name && e.Phase == v1alpha1.VMPhaseReady }) {
				t.Errorf("the VM with the pod is gone: %+v", np.Status.VMs)
			}
			if !strings.Contains(s.says(), tt.says) || cordonedNodes(t, s.name) != 0 {
				t.Errorf("says %q, want %q; %d nodes cordoned", s.says(), tt.says, cordonedNodes(t, s.name))
			}
		})
	}
}

// moving waits until a node is cordoned to replace its VM.
func (s *replacing) moving() {
	s.t.Helper()
	s.until("moving", func() bool {
		var nodes corev1.NodeList
		if err := k8sClient.List(context.Background(), &nodes, client.MatchingLabels{nodePoolLabel: s.name}); err != nil {
			s.t.Fatal(err)
		}
		return slices.ContainsFunc(nodes.Items, func(n corev1.Node) bool { _, ours := replacingSince(&n); return ours && n.Spec.Unschedulable }) && s.left() == s.n
	})
}

func (s *replacing) edit(change func(*v1alpha1.VMNodePoolSpec)) {
	s.t.Helper()
	np := getNodePool(s.t, s.name)
	change(&np.Spec)
	if err := k8sClient.Update(context.Background(), &np); err != nil {
		s.t.Fatal(err)
	}
}

// What changes in the middle of a replacement.
func TestReplaceOutdatedMeanwhile(t *testing.T) {
	outdatedBudget := func(nodes string) func(*v1alpha1.VMNodePoolSpec) {
		return func(s *v1alpha1.VMNodePoolSpec) {
			s.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: nodes, Reasons: []v1alpha1.DisruptionReason{v1alpha1.DisruptionOutdated}}}
		}
	}
	t.Run("budget closes and opens", func(t *testing.T) {
		s := startReplacing(t, "replace-window", 2, nil)
		s.change()
		s.moving()
		s.edit(outdatedBudget("0"))
		s.passes(20)
		if s.left() != 2 || cordonedNodes(t, s.name) != 0 || s.usable() != 3 {
			t.Fatalf("%d old VMs, %d cordoned, %d usable; want 2, 0, 3: %s", s.left(), cordonedNodes(t, s.name), s.usable(), s.says())
		}
		s.now = s.now.Add(maxTryAgain)
		s.edit(outdatedBudget("1"))
		s.until("replaced", s.finished)
		if s.most != 3 {
			t.Errorf("%d VMs at once, want 3", s.most)
		}
	})
	t.Run("turned off", func(t *testing.T) {
		s := startReplacing(t, "replace-off", 2, nil)
		s.change()
		s.moving()
		if avoidedNodes(t, s.name) != 2 {
			t.Errorf("%d nodes are avoided, want both outdated ones", avoidedNodes(t, s.name))
		}
		s.edit(func(s *v1alpha1.VMNodePoolSpec) { s.Disruption.Outdated = v1alpha1.OutdatedKeep })
		s.passes(10)
		np := getNodePool(t, s.name)
		if len(np.Status.VMs) != 2 || np.Status.ExtraVMs != 0 || cordonedNodes(t, s.name) != 0 || s.says() != "" || s.left() != 1 {
			t.Errorf("%d VMs, %d extra, %d cordoned, %d old, says %q; want 2 VMs, one of them old", len(np.Status.VMs), np.Status.ExtraVMs, cordonedNodes(t, s.name), s.left(), s.says())
		}
		if n := avoidedNodes(t, s.name); n != 0 {
			t.Errorf("%d nodes still have the taint", n)
		}
	})
	t.Run("another leader each time", func(t *testing.T) {
		s := startReplacing(t, "replace-leader", 2, nil)
		s.change()
		s.until("replaced", func() bool {
			old := s.r
			s.r = newNodePoolReconciler(s.pve)
			s.r.Now, s.r.DrainTimeout, s.r.ResyncPeriod = old.Now, old.DrainTimeout, old.ResyncPeriod
			return s.finished()
		})
		if s.most != 3 || s.fewest < 2 {
			t.Errorf("at most %d VMs, at least %d usable, want 3 and 2", s.most, s.fewest)
		}
	})
	t.Run("changed again", func(t *testing.T) {
		s := startReplacing(t, "replace-again", 2, nil)
		s.change()
		s.moving()
		s.edit(func(s *v1alpha1.VMNodePoolSpec) { s.VM.CPUType = "host" })
		s.until("replaced", s.finished)
		s.passes(3)
		if s.most != 3 || s.fewest < 2 || !s.finished() {
			t.Errorf("at most %d VMs, at least %d usable, want 3 and 2", s.most, s.fewest)
		}
	})
	t.Run("changed back", func(t *testing.T) {
		s := startReplacing(t, "replace-back", 2, nil)
		s.change()
		s.moving()
		if avoidedNodes(t, s.name) != 2 {
			t.Errorf("%d nodes are avoided, want both outdated ones", avoidedNodes(t, s.name))
		}
		s.edit(func(s *v1alpha1.VMNodePoolSpec) { s.VM.CPUType = "" })
		s.passes(10)
		np := getNodePool(t, s.name)
		if s.left() != 2 || len(np.Status.VMs) != 2 || np.Status.ExtraVMs != 0 || cordonedNodes(t, s.name) != 0 {
			t.Errorf("%d old VMs of %d, %d extra, %d cordoned; want the 2 old ones", s.left(), len(np.Status.VMs), np.Status.ExtraVMs, cordonedNodes(t, s.name))
		}
		if n := avoidedNodes(t, s.name); n != 0 {
			t.Errorf("%d nodes still have the taint", n)
		}
	})
	t.Run("changed back without a new VM", func(t *testing.T) {
		s := startReplacing(t, "replace-back-fixed", 2, func(s *v1alpha1.VMNodePoolSpec) { s.VMNames = []string{"back-a", "back-b"} })
		s.change()
		s.moving()
		if avoidedNodes(t, s.name) != 2 {
			t.Errorf("%d nodes are avoided, want both outdated ones", avoidedNodes(t, s.name))
		}
		s.edit(func(s *v1alpha1.VMNodePoolSpec) { s.VM.CPUType = "" })
		s.passes(4)
		if s.left() != 2 || cordonedNodes(t, s.name) != 0 || !strings.HasPrefix(s.says(), "False UpToDate") {
			t.Errorf("%d old VMs, %d cordoned, says %q; want both to take pods", s.left(), cordonedNodes(t, s.name), s.says())
		}
		if n := avoidedNodes(t, s.name); n != 0 {
			t.Errorf("%d nodes still have the taint", n)
		}
	})
	t.Run("fewer replicas", func(t *testing.T) {
		s := startReplacing(t, "replace-fewer", 3, nil)
		s.change()
		s.until("begun", func() bool { return s.left() == 2 })
		s.edit(func(s *v1alpha1.VMNodePoolSpec) { s.Replicas = ptr(int32(1)) })
		s.n = 1
		s.until("replaced", s.finished)
	})
	t.Run("pod doesn't leave", func(t *testing.T) {
		s := startReplacing(t, "replace-slow", 1, nil)
		// Its name keeps the kubelets of this test from stopping it.
		podOn(t, getNodePool(t, s.name).Status.VMs[0].Name, "slow-pod", owned("100m", func(p *corev1.Pod) { p.Finalizers = []string{"example.com/slow"} }))
		defer func() {
			var pod corev1.Pod
			if k8sClient.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: "slow-pod"}, &pod) == nil {
				pod.Finalizers = nil
				_ = k8sClient.Update(context.Background(), &pod)
			}
		}()
		s.change()
		s.moving()
		s.passes(int(DefaultDrainTimeout/(30*time.Second)) + 3)
		if s.left() != 1 || cordonedNodes(t, s.name) != 0 {
			t.Errorf("%d old VMs, %d cordoned; want it to stay: %s", s.left(), cordonedNodes(t, s.name), s.says())
		}
	})
}

// VMs with fixed names give them to their successors.
func TestReplaceOutdatedFixedNames(t *testing.T) {
	names := []string{"fixed-a", "fixed-b"}
	s := startReplacing(t, "replace-fixed", 2, func(s *v1alpha1.VMNodePoolSpec) { s.VMNames = names })
	s.change()
	s.pass()
	if np := getNodePool(t, s.name); np.Status.OutdatedVMs != 2 {
		t.Fatalf("%d VMs are outdated, want 2", np.Status.OutdatedVMs)
	}
	s.until("replaced", func() bool {
		np := getNodePool(t, s.name)
		return np.Status.OutdatedVMs == 0 && len(np.Status.VMs) == 2 && s.usable() == 2
	})
	var got []string
	for _, e := range getNodePool(t, s.name).Status.VMs {
		got = append(got, e.Name)
	}
	if !slices.Equal(got, names) || s.most != 2 || s.fewest < 1 {
		t.Errorf("VMs %v, at most %d, at least %d usable; want %v, 2 and 1", got, s.most, s.fewest, names)
	}
}

// VMs without Kubernetes nodes are replaced too.
func TestReplaceOutdatedWithoutNodes(t *testing.T) {
	s := startReplacing(t, withoutNodes, 2, nil)
	s.change()
	s.until("replaced", s.finished)
	if s.most != 3 || s.fewest < 2 {
		t.Errorf("at most %d VMs, at least %d Ready, want 3 and 2", s.most, s.fewest)
	}
}

// In a pool that scales with its pods, nodes in use are replaced, and one that is empty anyway
// goes without a new VM. Afterwards the pool still goes to zero.
func TestReplaceOutdatedScaling(t *testing.T) {
	t.Run("soon", func(t *testing.T) { replaceScaling(t, "replace-soon", "30s") }) // less than the new VM is empty for
	t.Run("later", func(t *testing.T) { replaceScaling(t, "replace-later", "5m") })
}

func replaceScaling(t *testing.T, name, after string) {
	_, r, pass := emptySetup(t, name, 0, 3, func(s *v1alpha1.VMNodePoolSpec) {
		s.Disruption.Outdated = v1alpha1.OutdatedReplace
		s.Disruption.ConsolidateAfter = after
	})
	first := map[string]bool{}
	vms := getNodePool(t, name).Status.VMs
	// The oldest is the empty one, because it would be replaced first.
	slices.SortStableFunc(vms, func(a, b v1alpha1.VMStatus) int { return createdAt(a, r.Now()).Compare(createdAt(b, r.Now())) })
	for i, e := range vms {
		first[e.Name] = true
		if i > 0 {
			podOn(t, e.Name, name+"-pod-"+string(rune('a'+i)), owned("1500m", nil))
		}
	}
	np := getNodePool(t, name)
	np.Spec.VM.CPUType = "x86-64-v3"
	update(t, &np)

	most, moved, created := 0, 0, map[string]bool{}
	step := func() {
		t.Helper()
		pass(30 * time.Second)
		np := getNodePool(t, name)
		most = max(most, len(activeVMs(np.Status.VMs)))
		for i, e := range np.Status.VMs {
			if !first[e.Name] {
				created[e.Name] = true
			}
			if e.Phase != v1alpha1.VMPhaseReady || !nodeGone(t, e.Name) {
				continue
			}
			joinNodes(t, name, 0)
			node := nodeOf(t, name, i)
			for c := range node.Status.Conditions {
				node.Status.Conditions[c].LastTransitionTime = metav1.NewTime(r.Now())
			}
			if err := k8sClient.Status().Update(context.Background(), node); err != nil {
				t.Fatal(err)
			}
		}
		for range stopPods(t, name+"-pod-") { // the Deployment's new pod finds the free node
			moved++
			placed := false
			slices.SortStableFunc(np.Status.VMs, func(a, b v1alpha1.VMStatus) int { return len(a.Outdated) - len(b.Outdated) })
			for _, e := range np.Status.VMs {
				var pods corev1.PodList
				if err := k8sClient.List(context.Background(), &pods, client.InNamespace("default")); err != nil {
					t.Fatal(err)
				}
				if e.Phase == v1alpha1.VMPhaseReady && !nodeGone(t, e.Name) && !isCordoned(t, e.Name) && !slices.ContainsFunc(pods.Items, func(p corev1.Pod) bool { return p.Spec.NodeName == e.Name }) {
					podOn(t, e.Name, name+"-pod-"+string(rune('m'+moved)), owned("1500m", nil))
					placed = true
					break
				}
			}
			if !placed {
				t.Fatalf("an evicted pod has no node: %+v", np.Status)
			}
		}
	}
	old := func() (n int) {
		for _, e := range getNodePool(t, name).Status.VMs {
			if first[e.Name] {
				n++
			}
		}
		return n
	}
	for i := 0; old() > 0 || vmsLeft(t, name) != 2; i++ {
		if step(); i > 120 {
			t.Fatalf("%d old VMs of %d after an hour: %+v", old(), vmsLeft(t, name), getNodePool(t, name).Status)
		}
	}
	np = getNodePool(t, name)
	if moved != 2 || len(created) != 2 || most > 4 || np.Status.DesiredReplicas != 2 || np.Status.ExtraVMs != 0 {
		t.Errorf("%d pods moved, %d VMs created, at most %d at once, %d desired, %d extra; want 2, 2, at most 4, 2, 0", moved, len(created), most, np.Status.DesiredReplicas, np.Status.ExtraVMs)
	}
	var pods corev1.PodList
	if err := k8sClient.List(context.Background(), &pods, client.InNamespace("default")); err != nil {
		t.Fatal(err)
	}
	for i := range pods.Items {
		if strings.HasPrefix(pods.Items[i].Name, name+"-pod-") {
			removeNow(t, &pods.Items[i])
		}
	}
	for i := 0; vmsLeft(t, name) > 0; i++ {
		if step(); i > 60 {
			t.Fatalf("%d VMs left without any pod", vmsLeft(t, name))
		}
	}
}

func avoided(node *corev1.Node) bool {
	return slices.ContainsFunc(node.Spec.Taints, func(t corev1.Taint) bool { return t.Key == outdatedTaint.Key })
}

// avoidedNodes is how many nodes of a pool have outdatedTaint.
func avoidedNodes(t *testing.T, name string) (n int) {
	t.Helper()
	for i, e := range getNodePool(t, name).Status.VMs {
		if !nodeGone(t, e.Name) && avoided(nodeOf(t, name, i)) {
			n++
		}
	}
	return n
}

func isCordoned(t *testing.T, name string) bool {
	t.Helper()
	var node corev1.Node
	if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: name}, &node); err != nil {
		t.Fatal(err)
	}
	return node.Spec.Unschedulable
}

// A pod that can run on its node only stays there, also when it has rules about other pods, which the
// operator leaves to the scheduler. With fixed names, the next VM has the node's name.
func TestReplaceOutdatedPinnedPod(t *testing.T) {
	selector := func(p *corev1.Pod, node string) {
		p.Spec.NodeSelector = map[string]string{corev1.LabelHostname: node}
	}
	apart := func(p *corev1.Pod, _ string) {
		p.Spec.Affinity = &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
			TopologyKey: corev1.LabelHostname, LabelSelector: &metav1.LabelSelector{MatchLabels: p.Labels},
		}}}}
	}
	for name, tt := range map[string]struct {
		pin   func(p *corev1.Pod, node string)
		tied  bool // its volume is on the node
		fixed bool // the pool has fixed names
		goes  bool
	}{
		"selector": {pin: selector},
		"affinity": {pin: func(p *corev1.Pod, node string) {
			p.Spec.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{node}}}}},
			}}}
		}},
		"apart-tied": {pin: apart, tied: true},
		"apart":      {pin: apart, goes: true},
		"fixed":      {pin: selector, fixed: true, goes: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := startReplacing(t, "replace-pin-"+name, 1, func(spec *v1alpha1.VMNodePoolSpec) {
				if tt.fixed {
					spec.VMNames = []string{"replace-pin-fixed-vm"}
				}
			})
			node := getNode(t, s.first[0])
			created := node.UID
			node.Labels[corev1.LabelHostname] = node.Name
			update(t, node)
			if tt.tied {
				tiedVolume(t, s.name, corev1.LabelHostname, node.Name)
			}
			pod := podOn(t, node.Name, s.name+"-a", owned("100m", func(p *corev1.Pod) {
				if tt.tied {
					using(s.name)(p)
				}
				tt.pin(p, node.Name)
			}))
			s.change()
			if tt.goes {
				s.until("replaced", func() bool {
					var n corev1.Node
					return podGone(t, pod) && (tt.fixed || s.finished()) && k8sClient.Get(context.Background(), client.ObjectKey{Name: node.Name}, &n) != nil || n.UID != "" && n.UID != created
				})
				return
			}
			s.passes(40)
			if s.most != 1 || s.left() != 1 || podGone(t, pod) || !strings.Contains(s.says(), "-a can't run on another node") {
				t.Errorf("up to %d VMs, %d of the first, says %q", s.most, s.left(), s.says())
			}
		})
	}
}
