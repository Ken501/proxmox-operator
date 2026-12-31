package controller

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/proxmox"
)

// TestChaosJoin does random things to a node pool and the HostConfig that joins its VMs, while both
// Proxmox and the API server fail now and then. Both cordon and drain the same nodes. In the end
// every VM is a node with the right configuration that pods can go to, and nothing is left.
func TestChaosJoin(t *testing.T) {
	chaosSeeds(t, 2, func(t *testing.T, seed uint64) { chaosJoin(t, seed, false) })
}

// TestChaosJoinScaling does the same with a node pool that scales with the pods. In the end every pod
// must run, and every VM be needed.
func TestChaosJoinScaling(t *testing.T) {
	chaosSeeds(t, 2, func(t *testing.T, seed uint64) { chaosJoin(t, seed, true) })
}

func chaosJoin(t *testing.T, seed uint64, scaling bool) {
	ctx := context.Background()
	rnd := rand.New(rand.NewPCG(seed, 5))
	name := fmt.Sprintf("chaosjoin-%d", seed)
	if scaling {
		name = fmt.Sprintf("chaosjoinpods-%d", seed)
	}
	createClusterInfo(t)
	pve := newFakeProxmox()
	now := time.Now()

	np := validVMNodePool(name, readyConfig(t, pve, name+"-config", nil).Name)
	np.Spec.Replicas = ptr(int32(2))
	np.Spec.Disruption = v1alpha1.Disruption{Outdated: v1alpha1.OutdatedReplace}
	if scaling {
		np.Spec.Replicas = ptr(int32(0))
		np.Spec.Limits = &v1alpha1.Limits{MaxVMs: ptr(int32(4))}
		np.Spec.Scaling = &v1alpha1.Scaling{PendingPods: true}
		np.Spec.Disruption.ConsolidateAfter = "2m"
		if seed%4 < 2 {
			np.Spec.Disruption.ConsolidationPolicy = v1alpha1.WhenEmptyOrUnderutilized
		}
	}
	create(t, np)
	play := func(n int) []v1alpha1.Playbook {
		return []v1alpha1.Playbook{{Inline: fmt.Sprintf("- hosts: all\n  tasks: [] # config-%d\n", n)}}
	}
	hc := newHostConfig(name, func(s *v1alpha1.HostConfigSpec) {
		s.Hosts, s.VMNodePoolRef = nil, &v1alpha1.VMNodePoolReference{Name: name}
		s.Playbooks, s.KubeadmJoin = play(0), &v1alpha1.KubeadmJoin{}
		s.Rollout = &v1alpha1.Rollout{MaxUnavailable: "1", Drain: seed%2 == 0}
	})
	createSSHSecret(t, hc)
	create(t, hc)

	var did []string
	note := func(format string, args ...any) {
		did = append(did, now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
	}
	fatal := func(format string, args ...any) {
		t.Helper()
		var conds []string
		for _, c := range append(getNodePool(t, name).Status.Conditions, getHostConfig(t, name).Status.Conditions...) {
			conds = append(conds, fmt.Sprintf("%s %s: %s", c.Type, c.Status, c.Message))
		}
		t.Fatalf("%s\nconditions: %s\nbefore that:\n%s", fmt.Sprintf(format, args...), strings.Join(conds, "; "), strings.Join(did, "\n"))
	}
	must := func(err error) {
		t.Helper()
		if client.IgnoreNotFound(err) != nil {
			fatal("%v", err)
		}
	}

	trouble, apiTrouble := 0, 0
	flaky := flakyClient{k8sClient, func(what string, obj any) (error, error) {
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
	pve.before = func(call string) {
		if !strings.HasPrefix(call, "Resources") && !strings.HasPrefix(call, "VMConfig") && !strings.HasPrefix(call, "Guest") && !strings.HasPrefix(call, "Storages") {
			note("%.90s", call)
		}
		pve.err, pve.updateErr = nil, nil
		if rnd.IntN(100) >= trouble {
			return
		}
		if rnd.IntN(2) == 0 {
			pve.err = errors.New("something went wrong")
			note("%.90s fails", call)
		} else {
			pve.updateErr = &proxmox.APIError{StatusCode: 596, Message: "Connection timed out"}
		}
	}
	var pools *VMNodePoolReconciler
	var hosts *HostConfigReconciler
	restart := func() {
		pools, hosts = newNodePoolReconciler(pve), hostConfigReconciler()
		pools.Client, pools.Reader, hosts.Client, hosts.Reader = flaky, flaky, flaky, flaky
		pools.Now, hosts.Now = func() time.Time { return now }, func() time.Time { return now }
		pools.ScaleForPods = scaling
		pools.DrainTimeout, hosts.DrainTimeout, hosts.PodName = 10*time.Minute, 10*time.Minute, "operator-0"
	}
	restart()

	locked := func(f func()) {
		pve.mu.Lock()
		defer pve.mu.Unlock()
		f()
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
	running := func(vm string) (up bool) {
		locked(func() {
			up = slices.ContainsFunc(ours(), func(v *fakeVM) bool {
				return v.running && v.cfg["name"] == vm && slices.ContainsFunc(pve.nodes, func(n proxmox.Resource) bool { return n.Node == v.node && n.Status == "online" })
			})
		})
		return up
	}
	nodes := func() []corev1.Node {
		var list corev1.NodeList
		must(k8sClient.List(ctx, &list))
		return slices.DeleteFunc(list.Items, func(n corev1.Node) bool { return !strings.HasPrefix(n.Name, name+"-") })
	}

	type run struct {
		hosts []string
		text  string
		ends  time.Time
	}
	active := map[types.UID]run{}
	has := map[string]string{} // VM → its configuration
	badRuns, finished := false, 0
	pods := &chaosPods{t: t, pool: name, now: func() time.Time { return now }, cpu: map[string]string{}, note: note, cordoned: map[string]bool{}, running: running,
		joined: func(vm string) bool { return has[vm] != "" }}
	otherPod := func() {
		app := fmt.Sprintf("%s-%d", name, rnd.IntN(3))
		if pods.cpu[app] != "" {
			note("pod %s goes", app)
			pods.remove(app)
			return
		}
		cpu := []string{"500m", "1", "1500m"}[rnd.IntN(3)]
		note("pod %s needs %s CPUs", app, cpu)
		pods.add(app, cpu)
	}
	ofRun := client.MatchingLabels{hostConfigLabel: name}
	tick := func() {
		hc := getHostConfig(t, name)
		var jobs batchv1.JobList
		must(k8sClient.List(ctx, &jobs, client.InNamespace(testNamespace), ofRun))
		for _, j := range jobs.Items {
			if done, _ := jobFinished(&j); done {
				continue
			}
			if _, known := active[j.UID]; !known {
				var files corev1.Secret
				must(k8sClient.Get(ctx, types.NamespacedName{Namespace: testNamespace, Name: j.Name}, &files))
				r := run{ends: now.Add(time.Duration(rnd.IntN(240)) * time.Second)}
				for _, data := range files.Data {
					if s := chaosText.FindString(string(data)); s != "" {
						r.text = s
					}
				}
				for _, s := range runsOf(hc) {
					if s.JobName == j.Name {
						r.hosts = s.Hosts
					}
				}
				note("Job %s starts on %v with %s", j.Name, r.hosts, r.text)
				for _, other := range active {
					for _, h := range other.hosts {
						if slices.Contains(r.hosts, h) {
							fatal("%s is in two runs", h)
						}
					}
				}
				active[j.UID] = r
			}
			r := active[j.UID]
			if now.Before(r.ends) {
				continue
			}
			var out strings.Builder
			ok := true
			for _, h := range r.hosts {
				if !running(h) || badRuns && rnd.IntN(2) == 0 {
					ok = false
					fmt.Fprintln(&out, h, "unreachable")
					continue
				}
				has[h] = r.text
				fmt.Fprintln(&out, h, "ok")
				if scaling {
					continue // pods.tick lets it join
				}
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: h, Labels: map[string]string{nodePoolLabel: name}}}
				if k8sClient.Get(ctx, client.ObjectKeyFromObject(node), node) != nil {
					create(t, node)
				}
			}
			note("Job %s ends: %q", j.Name, out.String())
			finishJob(t, j.Name, out.String(), ok)
			finished++
			delete(active, j.UID)
		}
		if scaling {
			pods.tick()
			return
		}
		for _, n := range nodes() {
			if up := running(n.Name); up != isNodeReady(&n) {
				nodeReadyIs(t, n.Name, map[bool]corev1.ConditionStatus{true: corev1.ConditionTrue, false: corev1.ConditionUnknown}[up])
			}
		}
	}

	phases, states, cordons := map[string]v1alpha1.VMPhase{}, "", map[string]string{}
	pass := func() {
		tick()
		one := func(what string, err error) {
			if err != nil {
				note("pass of the %s: %.200v", what, err)
			}
		}
		if rnd.IntN(2) == 0 {
			one("HostConfig", reconcileOnce(t, hosts, name))
			one("pool", reconcileOnce(t, pools, name))
		} else {
			one("pool", reconcileOnce(t, pools, name))
			one("HostConfig", reconcileOnce(t, hosts, name))
		}
		now = now.Add(time.Duration(5+rnd.IntN(56)) * time.Second)
		for _, e := range getNodePool(t, name).Status.VMs {
			if phases[e.Name] != e.Phase {
				note("VM %s (%d) is %s: %s", e.Name, e.VMID, e.Phase, e.Message)
				phases[e.Name] = e.Phase
			}
		}
		if s := strings.ReplaceAll(hostStates(getHostConfig(t, name)), name+"-", ""); s != states {
			states = s
			note("hosts: %s", s)
		}
		for _, n := range nodes() {
			if s := fmt.Sprint(n.Spec.Unschedulable, n.Annotations); s != cordons[n.Name] {
				cordons[n.Name] = s
				note("node %s is cordoned: %s", n.Name, s)
			}
		}
	}

	forgiven := map[string]bool{} // what the operator can't know of any more
	orphans := func() (left []string) {
		vms := map[string]bool{}
		locked(func() {
			for _, v := range ours() {
				vms[v.cfg["name"]] = true
			}
			for id := range pve.isos {
				if _, file, _ := strings.Cut(id, "iso/"+isoPrefix); !forgiven[id] && !vms[strings.TrimSuffix(file, ".iso")] {
					left = append(left, id)
				}
			}
		})
		for _, n := range nodes() {
			if !forgiven[n.Name] && !vms[n.Name] {
				left = append(left, n.Name)
			}
		}
		return left
	}
	forgive := func() {
		for _, id := range orphans() {
			forgiven[id] = true
		}
	}
	change := func(f func(*v1alpha1.VMNodePool)) {
		got := getNodePool(t, name)
		f(&got)
		must(k8sClient.Update(ctx, &got))
	}
	cores := int32(2)
	for range 60 {
		switch rnd.IntN(16) {
		case 0, 1:
			if scaling {
				otherPod()
				break
			}
			n := int32(rnd.IntN(4))
			note("scale to %d", n)
			change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = &n })
		case 2:
			trouble = []int{0, 5, 30}[rnd.IntN(3)]
			note("%d %% of the calls to Proxmox fail", trouble)
		case 3, 4:
			apiTrouble = []int{0, 5, 20, 100}[rnd.IntN(4)]
			note("%d %% of the calls to the API server fail", apiTrouble)
		case 5:
			note("the operator restarts")
			restart()
			forgive()
		case 6:
			locked(func() {
				if vms := ours(); len(vms) > 0 {
					if v := vms[rnd.IntN(len(vms))]; v.cfg["lock"] == "" {
						note("VM %d is deleted by hand", v.vmid)
						delete(pve.vms, v.vmid)
					}
				}
			})
		case 7:
			locked(func() {
				if vms := ours(); len(vms) > 0 {
					v := vms[rnd.IntN(len(vms))]
					note("VM %d stops", v.vmid)
					v.running = false
				}
			})
		case 8:
			cores++
			note("%d cores", cores)
			change(func(np *v1alpha1.VMNodePool) { np.Spec.VM.Cores = cores })
		case 9, 10:
			n := rnd.IntN(3)
			note("configuration %d", n)
			hc := getHostConfig(t, name)
			hc.Spec.Playbooks = play(n)
			must(k8sClient.Update(ctx, hc))
		case 11:
			badRuns = !badRuns
			note("bad runs: %v", badRuns)
		case 12:
			node := &pve.nodes[rnd.IntN(len(pve.nodes))]
			locked(func() {
				node.Status = map[bool]string{true: "offline", false: "online"}[node.Status == "online"]
				note("%s is %s", node.Node, node.Status)
			})
		}
		if rnd.IntN(3) > 0 {
			pve.completeClones()
		}
		pve.completeTasks("OK")
		pass()
	}

	trouble, apiTrouble, badRuns = 0, 0, false
	locked(func() {
		for i := range pve.nodes {
			pve.nodes[i].Status = "online"
		}
	})
	note("calm")
	wrong := func() string {
		np, hc := getNodePool(t, name), getHostConfig(t, name)
		vms, want := ours(), int(*np.Spec.Replicas)
		if scaling {
			if what := pods.wrong(np.Status.VMs); what != "" {
				return what
			}
			want = len(np.Status.VMs)
		}
		if len(np.Status.VMs) != want || len(vms) != want {
			return fmt.Sprintf("%d VMs in the status and %d in Proxmox, want %d", len(np.Status.VMs), len(vms), want)
		}
		if hc.Status.CurrentRun != nil {
			return "a run is going on"
		}
		text := chaosText.FindString(hc.Spec.Playbooks[0].Inline)
		for _, e := range np.Status.VMs {
			if e.Phase != v1alpha1.VMPhaseReady || len(e.Outdated) > 0 {
				return fmt.Sprintf("VM %+v", e)
			}
			if has[e.Name] != text || !slices.ContainsFunc(hc.Status.Hosts, func(h v1alpha1.HostStatus) bool {
				return h.Name == e.Name && h.State == v1alpha1.HostConfigured
			}) {
				return fmt.Sprintf("%s has %q, want %q; hosts: %s", e.Name, has[e.Name], text, hostStates(hc))
			}
		}
		there := nodes()
		for _, n := range there {
			marks := ""
			for _, a := range []string{deletingAnnotation, removingAnnotation, replacingAnnotation, drainedForAnnotation} {
				marks += n.Annotations[a]
			}
			if !forgiven[n.Name] && (n.Spec.Unschedulable || marks != "") {
				return fmt.Sprintf("node %s is cordoned: %v, %v", n.Name, n.Spec.Unschedulable, n.Annotations)
			}
		}
		if left := orphans(); len(left) > 0 {
			return fmt.Sprintf("left without a VM: %v", left)
		}
		if want > 0 && conditionStatus(hc.Status.Conditions, v1alpha1.ConditionReady) != metav1.ConditionTrue {
			return "the HostConfig isn't Ready"
		}
		var secrets corev1.SecretList
		must(k8sClient.List(ctx, &secrets, ofRun))
		if len(secrets.Items) > 0 {
			return "Secret " + secrets.Items[0].Name + " is left"
		}
		return ""
	}
	settle := func() {
		what, good := "", 0
		for range 200 {
			pve.completeClones()
			pve.completeTasks("OK")
			pass()
			if what = wrong(); what != "" {
				good = 0
			} else if good++; good == 5 {
				return
			}
		}
		fatal("%s", what)
	}
	settle()
	before := finished
	for range 20 {
		if scaling {
			break // it may still find that one VM less is enough
		}
		pass()
	}
	if finished != before {
		fatal("%d more runs although nothing changed", finished-before)
	}
	note("nothing is needed any more")
	change(func(np *v1alpha1.VMNodePool) { np.Spec.Replicas = ptr(int32(0)) })
	for app := range pods.cpu {
		pods.remove(app)
	}
	settle()
	must(k8sClient.Delete(ctx, getHostConfig(t, name)))
	must(k8sClient.Delete(ctx, ptr(getNodePool(t, name))))
	_ = reconcileOnce(t, pools, name)
}

func conditionStatus(conditions []metav1.Condition, name string) metav1.ConditionStatus {
	for _, c := range conditions {
		if c.Type == name {
			return c.Status
		}
	}
	return metav1.ConditionUnknown
}
