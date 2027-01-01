package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// TestChaos does random things to a node pool and its Proxmox, and then leaves them alone. The pool
// must never have too many VMs or touch those of others, and end up as its spec says, with nothing
// left behind. CHAOS_SEEDS=from-to runs other seeds than the few of every run.
func TestChaos(t *testing.T) {
	chaosSeeds(t, 8, func(t *testing.T, seed uint64) { chaos(t, seed, false, false) })
}

// TestChaosScaling does the same to a node pool that scales with the pods. In the end every pod must
// run and no VM be left without one.
func TestChaosScaling(t *testing.T) {
	chaosSeeds(t, 2, func(t *testing.T, seed uint64) { chaos(t, seed, true, false) })
}

// TestChaosOptions does the same to node pools that use more of what they can: names with the
// address, repair, failover, more sizes, and other ways to choose the Proxmox nodes.
func TestChaosOptions(t *testing.T) {
	chaosSeeds(t, 4, func(t *testing.T, seed uint64) { chaos(t, seed, seed%4 != 0, true) })
}

// chaosOptions turns on some options of a node pool.
func chaosOptions(seed uint64, s *v1alpha1.VMNodePoolSpec) (said []string) {
	rnd := rand.New(rand.NewPCG(seed, 2))
	s.Kubernetes = &v1alpha1.KubernetesNode{Labels: map[string]string{"zone": "a"}}
	some := func(what string, f func()) {
		if rnd.IntN(2) == 0 {
			said = append(said, what)
			f()
		}
	}
	some("names with address", func() { s.VMNameTemplate = fmt.Sprintf("{ip}-w%d-{random}", seed) })
	if s.VMNameTemplate == "" {
		some("names with nothing but the address", func() { s.VMNameTemplate = fmt.Sprintf("{ip}-w%d", seed) })
	}
	some("repair", func() { s.Repair = &v1alpha1.Repair{After: "3m", MaxUnhealthy: "100%"} })
	some("failover", func() { s.Failover = &v1alpha1.Failover{After: "3m", MaxNodes: 1} })
	some("budget", func() { s.Disruption.Budgets = []v1alpha1.DisruptionBudget{{Nodes: "1"}} })
	some("a budget for half of every hour", func() {
		s.Disruption.Budgets = append(s.Disruption.Budgets, v1alpha1.DisruptionBudget{Nodes: "0", Schedule: "0 * * * *", Duration: "30m"})
	})
	some("placement", func() {
		s.Placement.Strategy = []v1alpha1.PlacementStrategy{v1alpha1.PlacementPack, v1alpha1.PlacementMostFreeMemory, v1alpha1.PlacementMostFreeCPU}[rnd.IntN(3)]
		s.Placement.Weights = map[string]v1alpha1.NodeWeight{"pve1": 3, "pve2": 0}
	})
	some("free memory", func() { s.Placement.MinFreeMemory = ptr(resource.MustParse("1Gi")) })
	if s.Scaling != nil {
		some("sizes", func() {
			s.Scaling.Sizes = []v1alpha1.VMSize{{Cores: 1, Memory: resource.MustParse("1Gi")}, {Cores: 4, Memory: resource.MustParse("8Gi")}}
		})
	}
	return said
}

func chaosSeeds(t *testing.T, to int, run func(*testing.T, uint64)) {
	from := 1
	if s := os.Getenv("CHAOS_SEEDS"); s != "" {
		if _, err := fmt.Sscanf(s, "%d-%d", &from, &to); err != nil {
			t.Fatal(err)
		}
	}
	for seed := from; seed <= to; seed++ {
		t.Run(strconv.Itoa(seed), func(t *testing.T) { run(t, uint64(seed)) })
	}
}

func chaos(t *testing.T, seed uint64, scaling, options bool) {
	const most = 4
	name := fmt.Sprintf("chaos-%d", seed)
	if scaling {
		name = fmt.Sprintf("chaospods-%d", seed)
	}
	if options {
		name = fmt.Sprintf("chaosopt-%d", seed)
	}
	rnd := rand.New(rand.NewPCG(seed, 1))
	pve := newFakeProxmox()
	now := time.Now()
	var did []string
	note := func(format string, args ...any) {
		did = append(did, now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
	}
	apiTrouble := 0 // the share of calls to the API server that fail, in percent
	// stuck has the apps whose pods can't be evicted, and what the API server says about them: one pod
	// with two PodDisruptionBudgets is an error, and one budget that is used up a request to wait.
	stuck := map[string]error{}
	asked := map[string]string{} // pods that were asked to leave in the last pass, and their nodes
	var mu sync.Mutex            // pods are evicted side by side
	flaky := flakyClient{k8sClient, func(what string, obj any) (error, error) {
		mu.Lock()
		defer mu.Unlock()
		if pod, ok := obj.(*corev1.Pod); ok && strings.Contains(what, "evict") {
			if what == "evict" {
				asked[pod.Name] = pod.Spec.NodeName
			}
			if why := stuck[pod.Labels["app"]]; why != nil {
				return why, nil
			}
		}
		if rnd.IntN(100) >= apiTrouble {
			return nil, nil
		}
		err := fmt.Errorf("no answer to %s %T", what, obj)
		if rnd.IntN(2) == 0 {
			note("%v", err)
			return err, nil
		}
		note("%v, but it's done", err)
		return nil, err
	}}
	var said []string // the events of the last pass
	restart := func() *VMNodePoolReconciler {
		r := newNodePoolReconciler(pve)
		r.Client, r.Reader = flaky, flaky
		r.Recorder = nil // the fake one blocks after 100 events
		if options {
			r.Recorder = chaosEvents(func(text string) { said = append(said, text) })
		}
		r.Now, r.DrainTimeout, r.ScaleForPods = func() time.Time { return now }, 10*time.Minute, scaling
		r.CheckAddresses, r.LabelNodes = options, options
		return r
	}
	r := restart()
	choose := func(s *v1alpha1.VMNodePoolSpec) {
		if options {
			note("with %s", strings.Join(chaosOptions(seed, s), ", "))
		}
	}
	if scaling {
		scalingPool(t, pve, name, func(s *v1alpha1.VMNodePoolSpec) {
			s.Replicas = ptr(int32(0))
			s.Disruption = v1alpha1.Disruption{Outdated: v1alpha1.OutdatedReplace, ConsolidateAfter: "2m"}
			if seed%2 == 0 {
				s.Disruption.ConsolidationPolicy = v1alpha1.WhenEmptyOrUnderutilized
			}
			choose(s)
		})
	} else {
		np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
		np.Spec.Replicas = ptr(int32(2))
		np.Spec.Disruption = v1alpha1.Disruption{Outdated: v1alpha1.OutdatedReplace}
		choose(&np.Spec)
		create(t, np)
	}
	spec := getNodePool(t, name).Spec
	// The agent of k3s never registers again, so that only another VM helps.
	k3s := options && scaling && spec.Repair != nil && seed%2 == 0
	if k3s {
		note("with k3s")
		hc := getHostConfig(t, name)
		hc.Spec.KubeadmJoin, hc.Spec.K3sJoin = nil, &v1alpha1.K3sJoin{ServerURL: "https://192.0.2.1:6443"}
		update(t, hc)
	}

	// Each VM can have a PCI device. Every Proxmox node has two, and somebody else's VM takes one at times.
	devices := options && seed%5 == 3
	if devices {
		note("with PCI devices")
		gpu := proxmox.PCIMapping{ID: "gpu-" + name}
		for _, node := range []string{"pve1", "pve2", "pve3"} {
			for i := 1; i <= 2; i++ {
				gpu.Map = append(gpu.Map, fmt.Sprintf("node=%s,path=0000:0%d:00,id=10de:1234", node, i))
			}
		}
		pve.mappings = []proxmox.PCIMapping{gpu}
		np := getNodePool(t, name)
		np.Spec.VM.PCIDevices = pciDevices(gpu.ID)
		update(t, &np)
	}
	takeDevice := func(taken bool) {
		if taken {
			note("another VM on pve1 has a device")
			pve.vms[100].cfg["hostpci0"] = "mapping=gpu-" + name
		} else {
			delete(pve.vms[100].cfg, "hostpci0")
		}
		pve.vms[100].running = taken
	}

	// The VMs can have static addresses in a second network, hardly more than they need.
	addresses := options && seed%5 == 2
	if addresses {
		note("with a second network")
		var cic v1alpha1.CloudInitConfig
		if err := k8sClient.Get(context.Background(), client.ObjectKey{Name: name + "-config"}, &cic); err != nil {
			t.Fatal(err)
		}
		cic.Spec.ExtraNetworks = []v1alpha1.ExtraNetworkSpec{extraNetwork("vmbr1", fmt.Sprintf("172.16.%d.11-172.16.%d.%d", seed%256, seed%256, 10+most+1))}
		update(t, &cic)
		if err := reconcileOnce(t, &CloudInitConfigReconciler{Client: k8sClient, Proxmox: pve}, cic.Name); err != nil {
			t.Fatal(err)
		}
	}

	// The VMs can have a firewall, which they must have before they run.
	var firewall *v1alpha1.Firewall
	setFirewall := func(port string) {
		note("the firewall lets port %s in", port)
		firewall = workersFirewall()
		firewall.Rules[0].Ports = []string{port}
		before := pve.before
		defer func() { pve.before = before }()
		pve.before, pve.err, pve.updateErr = nil, nil, nil
		changeFirewall(t, pve, name+"-config", func(cic *v1alpha1.CloudInitConfig) { cic.Spec.Firewall = firewall })
	}
	if options && seed%5 == 1 {
		setFirewall("22")
	}
	// open says what is wrong with the firewall of a VM, "" when it is as it should be.
	open := func(v *fakeVM) string {
		if firewall == nil {
			return ""
		}
		want, err := firewallRules(firewall)
		if err != nil {
			t.Fatal(err)
		}
		path := proxmox.GuestFirewall(v.node, "qemu", int64(v.vmid))
		if fw := pve.firewalls[path]; fw == nil || ptrValue(fw.options.Enable) != 1 || fw.options.PolicyIn != "DROP" || !slices.EqualFunc(fw.rules, want, sameRule) || !strings.Contains(v.cfg["net0"], firewallOn) {
			return fmt.Sprintf("the firewall of VM %d is %+v with %s", v.vmid, fw, v.cfg["net0"])
		}
		return ""
	}

	// The HostConfig can set the version of Kubernetes, which changes at times.
	patch := 0
	versions := options && scaling && !k3s && seed%3 == 0
	follows := []string{"", v1alpha1.SameAsCluster, v1alpha1.LatestPatch}[seed/3%3] // "" for an exact version
	setVersion := func() string {
		version := fmt.Sprintf("1.36.%d", patch)
		hc := getHostConfig(t, name)
		hc.Spec.KubeadmJoin.Versions = &v1alpha1.NodeVersions{Kubernetes: cmp.Or(follows, version)}
		update(t, hc)
		if follows == v1alpha1.LatestPatch {
			hc.Status.KubernetesVersions = &v1alpha1.KubernetesVersions{Version: version}
			if err := k8sClient.Status().Update(context.Background(), hc); err != nil {
				t.Fatal(err)
			}
		}
		note("Kubernetes %s %s", follows, version)
		return version
	}
	// While the control plane is upgraded, its API servers have different versions.
	upgrading := false
	serverVersion := func() string {
		version := patch
		if upgrading && version > 0 {
			version -= rand.IntN(2)
		}
		return fmt.Sprintf("1.36.%d", version)
	}
	if versions && follows == v1alpha1.SameAsCluster {
		upgraded := setVersion
		setVersion = func() string {
			upgrading = patch > 0
			return upgraded()
		}
		start := restart
		restart = func() *VMNodePoolReconciler {
			r := start()
			r.ServerVersion = func() (string, error) { return "v" + serverVersion(), nil }
			return r
		}
		r = restart()
	}

	fatal := func(format string, args ...any) {
		t.Helper()
		var conds []string
		for _, c := range getNodePool(t, name).Status.Conditions {
			conds = append(conds, fmt.Sprintf("%s %s: %s", c.Type, c.Status, c.Message))
		}
		t.Fatalf("%s\nconditions: %s\nbefore that:\n%s", fmt.Sprintf(format, args...), strings.Join(conds, "; "), strings.Join(did, "\n"))
	}
	ours := func() (vms []*fakeVM) {
		for id, v := range pve.vms {
			if !v.template && id != 100 {
				vms = append(vms, v)
			}
		}
		slices.SortFunc(vms, func(a, b *fakeVM) int { return a.vmid - b.vmid })
		return vms
	}
	locked := func(f func()) {
		pve.mu.Lock()
		defer pve.mu.Unlock()
		f()
	}
	// hung are VMs that run, but whose kubelet doesn't, until they are started again.
	hung := map[int]bool{}
	// firstName is the name that a VM was created with, which its ISO keeps.
	firstName := func(v *fakeVM) string { return cmp.Or(nameFromISO(v.cfg["ide2"]), v.cfg["name"]) }
	// apart are VMs whose node was deleted, and whose kubelet registers again when it is started. Later
	// VMs can have the same VMID and name.
	apart := map[*fakeVM]bool{}
	isApart := func(vm string) (is bool) {
		locked(func() {
			is = slices.ContainsFunc(ours(), func(v *fakeVM) bool { return apart[v] && v.cfg["name"] == vm })
		})
		return is
	}
	isHung := func(vm string) (is bool) {
		locked(func() {
			is = slices.ContainsFunc(ours(), func(v *fakeVM) bool { return hung[v.vmid] && v.cfg["name"] == vm })
		})
		return is
	}
	// orphans are ISOs without a VM. The operator can't know of those that it forgot in a restart or
	// with the status.
	forgiven := map[string]bool{}
	orphans := func() (isos []string) {
		locked(func() {
			for id := range pve.isos {
				if !forgiven[id] && !slices.ContainsFunc(ours(), func(v *fakeVM) bool { return strings.HasSuffix(id, "/"+isoFile(firstName(v))) }) {
					isos = append(isos, id)
				}
			}
		})
		return isos
	}
	forgive := func() {
		for _, id := range orphans() {
			forgiven[id] = true
		}
	}
	one := func(f func(*fakeVM)) {
		locked(func() {
			if vms := ours(); len(vms) > 0 {
				if v := vms[rnd.IntN(len(vms))]; v.cfg["lock"] == "" {
					f(v)
				}
			}
		})
	}
	// shared says which VMs run with the same static address, "" when none do.
	shared := func() (what string) {
		locked(func() {
			has := map[string]*fakeVM{}
			for _, v := range ours() {
				if _, extra := recordedAddresses(v.cfg); v.running && len(extra) > 0 {
					if o := has[extra[0]]; o != nil {
						what = fmt.Sprintf("VMs %d and %d run with the address %s", o.vmid, v.vmid, extra[0])
					}
					has[extra[0]] = v
				}
			}
		})
		return what
	}
	change := func(f func(*v1alpha1.VMNodePool)) {
		got := getNodePool(t, name)
		f(&got)
		if err := k8sClient.Update(context.Background(), &got); err != nil {
			fatal("update: %v", err)
		}
	}
	pods := &chaosPods{t: t, pool: name, now: func() time.Time { return now }, cpu: map[string]string{}, note: note, cordoned: map[string]bool{}, running: func(vm string) (up bool) {
		locked(func() {
			up = slices.ContainsFunc(ours(), func(v *fakeVM) bool {
				return v.running && !hung[v.vmid] && v.cfg["name"] == vm && slices.ContainsFunc(pve.nodes, func(n proxmox.Resource) bool { return n.Node == v.node && n.Status == "online" })
			})
		})
		return up
	}}
	if versions {
		pods.version, pods.kubelets = setVersion(), map[string]string{}
		pods.install = func() string {
			if follows != v1alpha1.SameAsCluster {
				return pods.version
			}
			return serverVersion()
		}
	}
	pods.stuck = stuck
	pods.joined = func(vm string) bool { return !isApart(vm) }
	if options && scaling && seed%5 == 0 {
		pods.spread = 1 + int32(seed%2)
		note("the pods must be spread evenly over at least %d node(s)", pods.spread)
	}
	if options && scaling && seed%7 == 0 {
		pods.class, pods.claims = name, map[string]int{}
		storageClass(t, name, "csi.example.com", storagev1.VolumeBindingWaitForFirstConsumer, []string{"a", "b"}[:1+seed%2]...)
		pods.away, pods.local = name+"-0", name+"-1"
		note("the pods have volumes; that of %s is elsewhere, and that of %s stays on its node", pods.away, pods.local)
	}
	// otherPod adds or removes a pod. There are few enough for one VM each and one that is replaced.
	otherPod := func() {
		app := fmt.Sprintf("%s-%d", name, rnd.IntN(most-1))
		if pods.cpu[app] != "" {
			note("pod %s goes", app)
			pods.remove(app)
			return
		}
		cpu := []string{"500m", "1", "1500m"}[rnd.IntN(3)]
		note("pod %s needs %s CPUs", app, cpu)
		pods.add(app, cpu)
	}
	trouble := 0 // the share of calls that fail, in percent
	twice := 0   // a VM that was started while it ran
	pve.before = func(call string) {
		if !strings.HasPrefix(call, "Resources") && !strings.HasPrefix(call, "VMConfig") && !strings.HasPrefix(call, "Guest") && !strings.HasPrefix(call, "Storages") {
			note("%.90s", call)
		}
		twice = cmp.Or(twice, pve.startsRunning(call))
		pve.err, pve.updateErr = nil, nil
		if rnd.IntN(100) >= trouble {
			return
		}
		switch rnd.IntN(3) {
		case 0:
			pve.err = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		case 1:
			pve.err = errors.New("something went wrong")
		default:
			pve.updateErr = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		}
		if pve.err != nil {
			note("%s fails", call)
		}
	}
	// Each VM gets host keys of its own a while after its start, in place of the template's. The agents of
	// some may not read files: those VMs announce their key, or can't.
	type hostKey struct {
		key     string
		later   int // how often it isn't there yet
		mayNot  bool
		silence bool
	}
	const templateKey = 1e6
	keys := map[*fakeVM]*hostKey{}
	keyOf := func(vmid int) *hostKey {
		v := pve.vms[vmid]
		if keys[v] == nil {
			n := len(keys)
			keys[v] = &hostKey{key: testHostKey(templateKey + 1 + n), later: n % 4, mayNot: n%5 == 3, silence: n%10 == 3}
		}
		return keys[v]
	}
	if options {
		pve.guestFile = func(vmid int, path string) (string, error) {
			k := keyOf(vmid)
			switch {
			case k.mayNot:
				return "", &proxmox.APIError{StatusCode: http.StatusInternalServerError, Message: "Agent error: Command guest-file-open has been disabled"}
			case path == hostKeysMarker(nameFromISO(pve.vms[vmid].cfg["ide2"])):
				if k.later > 0 {
					k.later--
					return "", missingFile(path)
				}
				return "", nil
			case path == hostKeyFiles[0] && k.later > 0:
				return testHostKey(templateKey), nil
			case path == hostKeyFiles[0]:
				return k.key + " root@vm", nil
			}
			return "", missingFile(path)
		}
		pve.mountsOf = func(vmid int) []string {
			k := keyOf(vmid)
			mounts := []string{"/", "/run/pvekit/vm-of-before/" + announced(testHostKey(templateKey))}
			if k.later > 0 {
				k.later--
			} else if k.mayNot && !k.silence {
				mounts = append(mounts, "/run/pvekit/"+nameFromISO(pve.vms[vmid].cfg["ide2"])+"/"+announced(k.key))
			}
			return mounts
		}
	}
	// strangeKey says which VM has host keys that aren't its own, "" when none has.
	strangeKey := func(vms []v1alpha1.VMStatus) (what string) {
		locked(func() {
			for _, e := range vms {
				if v := pve.vms[int(e.VMID)]; options && v != nil && len(e.HostKeys) > 0 && e.Phase != v1alpha1.VMPhaseDeleting && !slices.Equal(e.HostKeys, []string{keyOf(v.vmid).key}) {
					what = fmt.Sprintf("VM %s (VMID %d) has the host key %s instead of %s", e.Name, e.VMID, e.HostKeys, keyOf(v.vmid).key)
				}
			}
		})
		return what
	}
	badStarts := false
	began := map[*fakeVM]bool{}
	exposed := "" // what was wrong with the firewall of a VM when it was started for the first time
	pve.startExit = func(vmid int) string {
		if v := pve.vms[vmid]; !began[v] {
			began[v], exposed = true, cmp.Or(exposed, open(v))
		}
		delete(hung, vmid)
		if !k3s {
			delete(apart, pve.vms[vmid])
		}
		if badStarts && rnd.IntN(2) == 0 {
			pve.vms[vmid].running = false
			note("start %d fails", vmid)
			return "start failed: QEMU exited with code 1"
		}
		return "OK"
	}
	// A Service with this address, "" for none: new VMs that get it must not be used.
	taken := ""
	take := func(address string) {
		note("a Service has the address %q", address)
		taken = address
		var s corev1.Service
		if err := k8sClient.Get(context.Background(), client.ObjectKey{Namespace: "default", Name: name}, &s); err != nil {
			fatal("reading the Service: %v", err)
		}
		s.Status.LoadBalancer.Ingress = nil
		if address != "" {
			s.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: address}}
		}
		if err := k8sClient.Status().Update(context.Background(), &s); err != nil {
			fatal("updating the Service: %v", err)
		}
	}
	if options {
		serviceWith(t, name, "")
	}
	addressed := map[string]bool{} // VMs whose address the operator knew after the last pass
	cores, gone, role := int32(2), false, defaultRole
	phases := map[string]v1alpha1.VMPhase{}
	// forgotten is how many VMs the operator may not find again, because they are still being cloned or
	// their node is offline.
	forgotten := 0
	// lost is how many VMs may wait for their Proxmox node with others in their place.
	lost := 0
	if spec.Failover != nil {
		lost = most
	}
	byHand := map[types.UID]bool{} // nodes that somebody has cordoned
	pass := func() {
		if upgrading && rnd.IntN(8) == 0 {
			upgrading = false
			note("all API servers have the new version")
		}
		if scaling && !gone {
			pods.tick()
			if options {
				joinHosts(t, name, func(vm string) bool { // over SSH, whatever the kubelet does
					return pods.running(vm) || isHung(vm)
				}, now)
			}
		}
		var joined []corev1.Node // before the pass
		if taken != "" {
			joined = pods.nodes()
		}
		old := map[string]bool{} // VMs that had another version before
		if !gone {
			for _, e := range getNodePool(t, name).Status.VMs {
				old[e.Name] = slices.Contains(e.Outdated, v1alpha1.OutdatedVersions)
			}
		}
		said = nil
		clear(asked)
		cordoned := map[string]int{} // by hand, before the pass: their VMIDs
		if len(byHand) > 0 {
			for _, n := range pods.nodes() {
				if byHand[n.UID] {
					cordoned[n.Name], _ = strconv.Atoi(n.Labels[vmidLabel])
				}
			}
		}
		pve.firewallErr = nil
		if rnd.IntN(100) < trouble {
			method := []string{"rules", "add", "delete", "options", "set"}[rnd.IntN(5)]
			note("the firewall doesn't answer to %q", method)
			pve.firewallErr = map[string]error{method: &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}}
		}
		err := reconcileOnce(t, r, name)
		if len(asked) > 0 { // one that can't leave doesn't keep the others
			for _, p := range pods.pods() {
				if _, ok := asked[p.Name]; !ok && p.DeletionTimestamp == nil && slices.Contains(slices.Collect(maps.Values(asked)), p.Spec.NodeName) {
					fatal("pod %s wasn't asked to leave %s, but these were: %v", p.Name, p.Spec.NodeName, asked)
				}
			}
		}
		if versions && follows != "" && !gone {
			st := getNodePool(t, name).Status
			for _, e := range st.VMs {
				if slices.Contains(e.Outdated, v1alpha1.OutdatedVersions) && !old[e.Name] && (st.NodeVersions == nil || now.Sub(st.NodeVersions.Since.Time) < 10*time.Minute) {
					fatal("VM %s is outdated by a version that may still change: %+v", e.Name, st.NodeVersions)
				}
			}
		}
		for _, b := range spec.Disruption.Budgets {
			if b.Schedule == "" || now.UTC().Minute() >= 30 {
				continue
			}
			for _, text := range said {
				if strings.Contains(text, "has run nothing since") || strings.Contains(text, "room on other nodes") || strings.Contains(text, "the VM is outdated") {
					fatal("the budget keeps all VMs now, but: %s", text)
				}
			}
		}
		if err != nil {
			note("pass: %v", err)
		}
		for _, n := range pods.nodes() {
			if byHand[n.UID] && !n.Spec.Unschedulable {
				fatal("node %s was cordoned by hand, and now it isn't any more: %v", n.Name, n.Annotations)
			}
		}
		for _, text := range said {
			if pods.home != "" && strings.Contains(text, pods.home) && strings.Contains(text, "room on other nodes") {
				for _, p := range pods.pods() {
					if p.Labels["app"] == pods.local && p.Spec.NodeName == pods.home {
						fatal("pod %s has its volume on its node, but: %s", p.Name, text)
					}
				}
			}
			for name := range cordoned {
				if strings.Contains(text, name) && (strings.Contains(text, "has run nothing since") || strings.Contains(text, "room on other nodes") || strings.Contains(text, "the VM is outdated") || strings.HasSuffix(text, fmt.Sprintf("deleting VM %s (VMID %d)", name, cordoned[name]))) {
					fatal("node %s was cordoned by hand, but: %s", name, text)
				}
			}
		}
		if !gone {
			if what := strangeKey(getNodePool(t, name).Status.VMs); what != "" {
				fatal("%s", what)
			}
		}
		if exposed != "" {
			fatal("a VM started, but %s", exposed)
		}
		if twice != 0 {
			fatal("VM %d is started, but it runs", twice)
		}
		if what := shared(); what != "" {
			fatal("%s", what)
		}
		now = now.Add(time.Duration(5+rnd.IntN(56)) * time.Second)
		if n := len(ours()); n > most+2+forgotten+lost {
			fatal("%d VMs", n)
		}
		names := map[string]bool{}
		if gone {
			return
		}
		for _, e := range getNodePool(t, name).Status.VMs {
			if names[e.Name] {
				fatal("two VMs are called %s", e.Name)
			}
			if phases[e.Name] != e.Phase {
				note("VM %s is %s: %s", e.Name, e.Phase, e.Message)
				phases[e.Name] = e.Phase
			}
			names[e.Name] = true
			if taken != "" && slices.Contains(e.Addresses, taken) && !addressed[e.Name] && !slices.ContainsFunc(joined, func(n corev1.Node) bool { return n.Name == e.Name }) {
				fatal("VM %s is used with the address of the Service", e.Name)
			}
			if e.TakenAddress != "" && e.Phase == v1alpha1.VMPhaseReady {
				fatal("VM %s is Ready with a taken address", e.Name)
			}
		}
		clear(addressed)
		for _, e := range getNodePool(t, name).Status.VMs {
			addressed[e.Name] = len(e.Addresses) > 0
		}
		locked(func() {
			if pve.vms[100] == nil || pve.vms[9000] == nil || pve.vms[9001] == nil {
				fatal("a VM of others is gone")
			}
		})
	}

	annotate := func(key, value string) {
		change(func(np *v1alpha1.VMNodePool) {
			if np.Annotations == nil {
				np.Annotations = map[string]string{}
			}
			np.Annotations[key] = value
		})
	}
	deleteNode := func() {
		nodes := pods.nodes()
		if len(nodes) == 0 {
			return
		}
		node := nodes[rnd.IntN(len(nodes))].Name
		locked(func() {
			for _, v := range ours() {
				if v.cfg["name"] == node {
					note("the node of VM %d is deleted", v.vmid)
					apart[v] = true
				}
			}
		})
		if isApart(node) {
			pods.forget(node)
		}
	}

	stick := func(app string) {
		stuck[app] = []error{nil, apierrors.NewInternalError(errors.New("This pod has more than one PodDisruptionBudget")), apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", 0)}[rnd.IntN(3)]
		note("evicting %s: %v", app, stuck[app])
	}
	// stickLeaving does it to one of the pods whose nodes are being emptied.
	stickLeaving := func() {
		nodes := pods.nodes()
		leaving := slices.DeleteFunc(pods.pods(), func(p corev1.Pod) bool {
			return !slices.ContainsFunc(nodes, func(n corev1.Node) bool { return n.Name == p.Spec.NodeName && n.Spec.Unschedulable })
		})
		if len(leaving) > 0 {
			stick(leaving[rnd.IntN(len(leaving))].Labels["app"])
		}
	}
	setRole := func(to string) {
		role = to
		note("the nodes have the role %q", role)
		change(func(np *v1alpha1.VMNodePool) {
			np.Spec.Kubernetes = &v1alpha1.KubernetesNode{Role: &to, Labels: map[string]string{"zone": "a"}}
		})
	}
	clearFirewall := func() {
		locked(func() {
			if paths := slices.Sorted(maps.Keys(pve.firewalls)); len(paths) > 0 {
				path := paths[rnd.IntN(len(paths))]
				note("somebody clears %s", path)
				pve.firewalls[path] = &fakeFirewall{}
			}
		})
	}
	// cordon does it to a node by hand, or lets pods on all of them again.
	cordon := func(on bool) {
		for _, n := range pods.nodes() {
			if on == n.Spec.Unschedulable || !on && !byHand[n.UID] {
				continue
			}
			note("somebody cordons node %s: %v", n.Name, on)
			n.Spec.Unschedulable = on
			if err := k8sClient.Update(context.Background(), &n); err != nil {
				fatal("cordoning: %v", err)
			}
			delete(byHand, n.UID)
			if on {
				byHand[n.UID] = true
				return
			}
		}
	}
	for range 60 {
		switch rnd.IntN(map[bool]int{false: 20, true: 37}[options]) {
		case 0:
			if scaling {
				otherPod()
				break
			}
			n := int32(rnd.IntN(most + 1))
			note("scale to %d", n)
			change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = &n })
		case 1:
			trouble = []int{0, 5, 30, 100}[rnd.IntN(4)]
			note("%d %% of the calls fail", trouble)
		case 2:
			note("the operator restarts")
			r = restart()
			forgive()
		case 3:
			known := getNodePool(t, name).Status.VMs
			unknown := ""
			one(func(v *fakeVM) {
				note("VM %d is deleted by hand", v.vmid)
				delete(pve.vms, v.vmid)
				if !has(known, v.cfg["name"]) {
					unknown = v.cfg["name"]
					forgiven[v.node+"/local:iso/"+isoFile(firstName(v))] = true
				}
			})
			pods.forget(unknown)
		case 4:
			one(func(v *fakeVM) { note("VM %d stops", v.vmid); v.running = false })
		case 5:
			badStarts = !badStarts
			note("bad starts: %v", badStarts)
		case 6:
			if versions && rnd.IntN(2) == 0 {
				patch++
				pods.version = setVersion()
				break
			}
			cores++
			note("%d cores", cores)
			change(func(np *v1alpha1.VMNodePool) { np.Spec.VM.Cores = cores })
		case 7:
			note("the status is lost")
			got := getNodePool(t, name)
			got.Status = v1alpha1.VMNodePoolStatus{}
			forgotten = len(ours())
			for _, n := range pods.nodes() { // the VM may be about to be deleted
				if !pods.running(n.Name) && !isHung(n.Name) {
					pods.forget(n.Name)
				}
			}
			if err := k8sClient.Status().Update(context.Background(), &got); err != nil {
				fatal("status: %v", err)
			}
			forgive()
		case 8:
			node := &pve.nodes[rnd.IntN(len(pve.nodes))]
			locked(func() {
				node.Status = map[bool]string{true: "offline", false: "online"}[node.Status == "online"]
				note("%s is %s", node.Node, node.Status)
			})
		case 9:
			if devices && rnd.IntN(2) == 0 {
				locked(func() { takeDevice(!pve.vms[100].running) })
				break
			}
			pve.slow = !pve.slow
			note("slow tasks: %v", pve.slow)
		case 10:
			note("tasks end with an error")
			pve.completeTasks("something went wrong")
		case 11:
			pve.agentDown = !pve.agentDown
			note("guest agents are down: %v", pve.agentDown)
		case 12:
			if vms := getNodePool(t, name).Status.VMs; len(vms) > 0 {
				which := vms[rnd.IntN(len(vms))].Name
				note("replace %s", which)
				annotate(v1alpha1.ReplaceAnnotation, which)
			}
		case 13, 14:
			if scaling {
				otherPod()
			}
		case 15, 16:
			apiTrouble = []int{0, 5, 20, 100}[rnd.IntN(4)]
			note("%d %% of the calls to the API server fail", apiTrouble)
		case 18, 19:
			pve.oldList = !pve.oldList
			note("Proxmox lists running VMs as stopped: %v", pve.oldList)
		case 30, 31:
			if firewall != nil && rnd.IntN(2) == 0 {
				setFirewall([]string{"22", "443", "8443"}[rnd.IntN(3)])
				break
			}
			clearFirewall()
		case 32:
			setRole([]string{"worker", "apps", ""}[rnd.IntN(3)])
		case 34, 35, 36:
			cordon(rnd.IntN(2) == 0)
		case 33:
			if nodes := pods.nodes(); len(nodes) > 0 {
				n := nodes[rnd.IntN(len(nodes))]
				note("somebody changes the labels of node %s", n.Name)
				n.Labels[cpuLabel] = "99"
				delete(n.Labels, vmidLabel)
				if err := k8sClient.Update(context.Background(), &n); err != nil {
					fatal("labels: %v", err)
				}
			}
		case 28, 29:
			if scaling {
				nodes := pods.nodes() // one that hasn't joined yet is up to the HostConfig
				one(func(v *fakeVM) {
					if v.running && slices.ContainsFunc(nodes, func(n corev1.Node) bool { return n.Name == v.cfg["name"] }) {
						note("the kubelet of VM %d hangs", v.vmid)
						hung[v.vmid] = true
					}
				})
			}
		case 20, 21:
			if scaling {
				deleteNode()
			}
		case 22:
			which := []string{"", "pve1", "pve2", "pve3"}[rnd.IntN(4)]
			note("Proxmox nodes under maintenance: %q", which)
			annotate(v1alpha1.MaintenanceAnnotation, which)
		case 25, 26, 27:
			if scaling {
				app := fmt.Sprintf("%s-%d", name, rnd.IntN(most-1))
				stick(app)
			}
		case 23, 24:
			take([]string{"", "10.0.0.102", "10.0.0.103", "10.0.0.104"}[rnd.IntN(4)])
		}
		if options && rnd.IntN(2) == 0 {
			stickLeaving()
		}
		if rnd.IntN(3) > 0 {
			pve.completeClones()
		}
		if rnd.IntN(3) > 0 {
			pve.completeTasks("OK")
		}
		pass()
	}

	// Everything works again.
	trouble, apiTrouble, badStarts, pve.slow, pve.agentDown, pve.oldList = 0, 0, false, false, false, false
	locked(func() {
		for i := range pve.nodes {
			pve.nodes[i].Status = "online"
		}
		if devices {
			takeDevice(false)
		}
	})
	if spec.Repair == nil {
		clear(hung)
		clear(apart)
	}
	if options {
		take("")
	}
	cordon(false)
	note("calm")
	for range 30 { // finds them all
		pve.completeClones()
		pve.completeTasks("OK")
		pass()
	}
	forgotten = 0
	// wrong says what isn't as it should be, "" when all is well.
	wrong := func(want int) string {
		st := getNodePool(t, name).Status
		if scaling {
			// Without repair, a VM whose node was deleted stays, but the pods get another one.
			used := slices.DeleteFunc(slices.Clone(st.VMs), func(e v1alpha1.VMStatus) bool { return spec.Repair == nil && isApart(e.Name) })
			if what := pods.wrong(used); what != "" {
				return what
			}
			want = len(st.VMs)
		}
		vms := ours()
		on := map[string]int{} // Proxmox node → its devices in use
		for _, v := range vms {
			if what := open(v); what != "" {
				return what
			}
			n := len(mappingsIn(v.cfg))
			if on[v.node] += n; devices != (n == 1) || on[v.node] > 2 {
				return fmt.Sprintf("VM %d has %d devices, and %s has given away %d", v.vmid, n, v.node, on[v.node])
			}
		}
		if len(st.VMs) != want || len(vms) != want {
			return fmt.Sprintf("%d VMs in the status and %d in Proxmox, want %d", len(st.VMs), len(vms), want)
		}
		held := pods.held() // these stay as they are
		for i, v := range vms {
			at := slices.IndexFunc(st.VMs, func(e v1alpha1.VMStatus) bool { return int(e.VMID) == v.vmid })
			if at < 0 {
				return fmt.Sprintf("VM %d isn't in the status", v.vmid)
			}
			e := st.VMs[at]
			if _, extra := recordedAddresses(v.cfg); addresses && len(extra) != 1 || !slices.Equal(extra, e.ExtraAddresses) {
				return fmt.Sprintf("VM %d has the addresses %q in Proxmox and %q in the status", v.vmid, extra, e.ExtraAddresses)
			}
			sized := v.cfg["cores"] == fmt.Sprint(cores) || spec.Scaling != nil && slices.ContainsFunc(spec.Scaling.Sizes, func(s v1alpha1.VMSize) bool { return v.cfg["cores"] == fmt.Sprint(s.Cores) })
			if np := getNodePool(t, name); !held[v.cfg["name"]] && inMaintenance(&np, v.node) || len(held) == 0 && np.Status.EmptiedProxmoxNodes != np.Annotations[v1alpha1.MaintenanceAnnotation] {
				return fmt.Sprintf("VM %d is on %s, and emptied are %q", i, v.node, np.Status.EmptiedProxmoxNodes)
			}
			if k := keyOf(v.vmid); options && (len(e.HostKeys) == 0) != k.silence || (len(e.HostKeys) == 0) == (e.HostKeysMessage == "") {
				return fmt.Sprintf("VM %d has the host keys %q (%s), want %+v", i, e.HostKeys, e.HostKeysMessage, k)
			}
			if e.Phase != v1alpha1.VMPhaseReady || !held[e.Name] && (len(e.Outdated) > 0 || !sized) || !v.running || v.cfg["name"] != e.Name || strings.HasPrefix(e.Name, "vm") {
				return fmt.Sprintf("VM %d is %+v, with %v", i, e, v.cfg)
			}
		}
		np := getNodePool(t, name)
		for _, n := range pods.nodes() {
			at := slices.IndexFunc(np.Status.VMs, func(e v1alpha1.VMStatus) bool { return e.Name == n.Name })
			if !options || at < 0 {
				continue
			}
			want := vmLabels(&np, np.Status.VMs[at], sizeOf(&np, &np.Status.VMs[at]))
			if role != "" {
				want[rolePrefix+role] = ""
			}
			for key, value := range n.Labels {
				if w, ok := want[key]; (strings.HasPrefix(key, "pvekit.dev/") || strings.HasPrefix(key, rolePrefix)) && (!ok || w != value) {
					return fmt.Sprintf("node %s has the label %s=%s, want %q", n.Name, key, value, want)
				}
				delete(want, key)
			}
			if len(want) > 0 {
				return fmt.Sprintf("node %s lacks the labels %q", n.Name, want)
			}
		}
		if left := orphans(); len(left) > 0 {
			return fmt.Sprintf("ISOs without a VM: %v", left)
		}
		return ""
	}
	// settle waits until all has been well for a while, which is longer than the operator waits for
	// anything when nothing fails.
	settle := func(want int) {
		what, well := "", 0
		for i := 0; i < 240 && well < 60; i++ {
			pve.completeClones()
			pve.completeTasks("OK")
			pass()
			if what = wrong(want); what == "" {
				well++
			} else {
				well = 0
			}
		}
		if well < 60 {
			fatal("%s", cmp.Or(what, "it doesn't stay as it should be"))
		}
	}

	settle(int(*getNodePool(t, name).Spec.Replicas))
	release := func() {
		if len(stuck) > 0 {
			clear(stuck)
			note("all pods can be evicted")
			settle(0)
		}
	}
	release()
	if options && scaling {
		for i := range most - 1 {
			if app := fmt.Sprintf("%s-%d", name, i); pods.cpu[app] == "" {
				pods.add(app, "500m")
			}
		}
		cores++
		note("%d cores, and pods that can't leave", cores)
		change(func(np *v1alpha1.VMNodePool) { np.Spec.VM.Cores = cores })
		for range 60 {
			stickLeaving()
			pve.completeClones()
			pve.completeTasks("OK")
			pass()
		}
		release()
	}
	if nodes := pods.nodes(); options && len(nodes) > 0 {
		cordon(true)
		cores++
		note("%d cores, and a cordoned node", cores)
		change(func(np *v1alpha1.VMNodePool) { np.Spec.VM.Cores = cores })
		for range 60 {
			pve.completeClones()
			pve.completeTasks("OK")
			pass()
		}
		kept := 0
		for _, n := range pods.nodes() {
			if byHand[n.UID] && has(getNodePool(t, name).Status.VMs, n.Name) {
				kept++
			}
		}
		if kept != 1 {
			fatal("the VM whose node was cordoned by hand is gone")
		}
		cordon(false)
		settle(0)
	}
	if options && scaling {
		deleteNode()
		settle(0)
		clear(apart)
	}
	if versions {
		patch++
		pods.version = setVersion()
		settle(0)
	}
	if slices.ContainsFunc(spec.Disruption.Budgets, func(b v1alpha1.DisruptionBudget) bool { return b.Schedule != "" }) {
		now = now.Truncate(time.Hour).Add(time.Hour)
		cores++
		note("%d cores, when the budget begins to keep all VMs", cores)
		change(func(np *v1alpha1.VMNodePool) { np.Spec.VM.Cores = cores })
		settle(len(ours()))
	}
	if options {
		clearFirewall()
		setRole("storage")
		settle(len(ours()))
		if firewall != nil {
			setFirewall("6443")
			settle(len(ours()))
		}
	}
	if vms := ours(); options && len(vms) > 0 {
		note("%s needs maintenance", vms[0].node)
		annotate(v1alpha1.MaintenanceAnnotation, vms[0].node)
		used := map[int]bool{} // also by the pools that other tests left
		if err := takenByPools(context.Background(), k8sClient, used); err != nil {
			fatal("%v", err)
		}
		next := 102 // 101 is a container
		for pve.vms[next] != nil || used[next] {
			next++
		}
		take(fmt.Sprintf("10.0.%d.%d", next/256, next%256))
		refused := func() bool {
			return slices.ContainsFunc(getNodePool(t, name).Status.VMs, func(e v1alpha1.VMStatus) bool { return e.TakenAddress != "" })
		}
		for i := 0; i < 60 && !refused(); i++ {
			pve.completeClones()
			pve.completeTasks("OK")
			pass()
		}
		if !refused() && !scaling {
			fatal("no VM got the address of the Service")
		}
		take("")
		settle(len(vms))
	}
	note("nothing is needed any more")
	change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = ptr(int32(0)) })
	for app := range pods.cpu {
		pods.remove(app)
	}
	settle(0)

	// The next sequence is faster without it.
	if err := k8sClient.Delete(context.Background(), ptr(getNodePool(t, name))); err != nil {
		t.Fatal(err)
	}
	gone = true
	pass()
}

// joinHosts records in the HostConfig that it has joined the VMs that run, as its Jobs would.
func joinHosts(t *testing.T, name string, running func(string) bool, now time.Time) {
	t.Helper()
	hc := getHostConfig(t, name)
	before := len(hc.Status.Hosts)
	changed := false
	var hosts []v1alpha1.HostStatus
	for _, e := range getNodePool(t, name).Status.VMs {
		i := slices.IndexFunc(hc.Status.Hosts, func(h v1alpha1.HostStatus) bool { return h.Name == e.Name })
		if i >= 0 && !hc.Status.Hosts[i].LastRunTime.Before(e.CreatedAt) {
			hosts = append(hosts, hc.Status.Hosts[i])
		} else if e.Phase == v1alpha1.VMPhaseReady && running(e.Name) {
			hosts = append(hosts, v1alpha1.HostStatus{Name: e.Name, Address: e.Addresses[0], State: v1alpha1.HostConfigured, LastRunTime: ptr(metav1.NewTime(now))})
			changed = true
		}
	}
	if !changed && len(hosts) == before {
		return
	}
	hc.Status.Hosts = hosts
	if err := k8sClient.Status().Update(context.Background(), hc); err != nil {
		t.Fatal(err)
	}
}

// chaosEvents gets the text of every event.
// announced is a host key as a part of a mount point.
func announced(key string) string {
	return strings.ReplaceAll(strings.Fields(key)[1], "/", "_")
}

type chaosEvents func(text string)

func (f chaosEvents) Eventf(_, _ runtime.Object, _, _, _, note string, args ...any) {
	f(fmt.Sprintf(note, args...))
}
