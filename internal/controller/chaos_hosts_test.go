package controller

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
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
)

// TestChaosHosts does random things to a HostConfig, its Jobs and its hosts' nodes. No host may be
// in two runs at once, spec.rollout must hold, and in the end every host has the configuration that
// the HostConfig says, with nothing left behind.
func TestChaosHosts(t *testing.T) { chaosSeeds(t, 4, chaosHosts) }

// flakyClient fails some calls, before or after they are done.
type flakyClient struct {
	client.Client
	fails func(what string, obj any) (before, after error)
}

type flakyStatus struct {
	client.SubResourceWriter
	fails func(what string, obj any) (before, after error)
}

func (c flakyClient) do(what string, obj any, f func() error) error {
	before, after := c.fails(what, obj)
	if before != nil {
		return before
	}
	return errors.Join(f(), after)
}

func (c flakyClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	return c.do("get", obj, func() error { return c.Client.Get(ctx, key, obj, opts...) })
}

func (c flakyClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	return c.do("list", list, func() error { return c.Client.List(ctx, list, opts...) })
}

func (c flakyClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	return c.do("create", obj, func() error { return c.Client.Create(ctx, obj, opts...) })
}

func (c flakyClient) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	return c.do("delete", obj, func() error { return c.Client.Delete(ctx, obj, opts...) })
}

func (c flakyClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	return c.do("update", obj, func() error { return c.Client.Update(ctx, obj, opts...) })
}

func (c flakyClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	return c.do("patch", obj, func() error { return c.Client.Patch(ctx, obj, patch, opts...) })
}

func (c flakyClient) Status() client.SubResourceWriter {
	return flakyStatus{c.Client.Status(), c.fails}
}

func (w flakyStatus) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	before, after := w.fails("status", obj)
	if before != nil {
		return before
	}
	return errors.Join(w.SubResourceWriter.Update(ctx, obj, opts...), after)
}

func (w flakyStatus) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	before, after := w.fails("status", obj)
	if before != nil {
		return before
	}
	return errors.Join(w.SubResourceWriter.Patch(ctx, obj, patch, opts...), after)
}

type flakyEvictions struct {
	client.SubResourceClient
	fails func(what string, obj any) (before, after error)
}

func (c flakyClient) SubResource(name string) client.SubResourceClient {
	return flakyEvictions{c.Client.SubResource(name), c.fails}
}

func (e flakyEvictions) Create(ctx context.Context, obj, sub client.Object, opts ...client.SubResourceCreateOption) error {
	what := "evict"
	if o := (&client.SubResourceCreateOptions{}).ApplyOptions(opts); len(o.DryRun) > 0 {
		what = "ask about evicting"
	}
	before, after := e.fails(what, obj)
	if before != nil {
		return before
	}
	return errors.Join(e.SubResourceClient.Create(ctx, obj, sub, opts...), after)
}

var chaosText = regexp.MustCompile(`# config-\d+`)

func chaosHosts(t *testing.T, seed uint64) {
	ctx := context.Background()
	rnd := rand.New(rand.NewPCG(seed, 3))
	name := fmt.Sprintf("chaoshosts-%d", seed)
	joins, drains := seed%2 == 0, seed%4 == 0
	// The groups of the tokens that hosts join with, and the version of a cluster of k3s or RKE2
	kind, group, version := seed/2%3, "system:bootstrappers:kubeadm:default-node-token", ""
	switch {
	case joins && kind == 0:
		createClusterInfo(t)
	case joins:
		group, version = "system:bootstrappers:k3s:default-node-token", []string{"", "v1.36.8+k3s1", "v1.36.8+rke2r1"}[kind]
		create(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": string(testCA(t))}})
	}
	play := func(n int) []v1alpha1.Playbook {
		return []v1alpha1.Playbook{{Inline: fmt.Sprintf("- hosts: all\n  tasks: [] # config-%d\n", n)}}
	}
	host := func(n int) v1alpha1.Host {
		return v1alpha1.Host{Name: fmt.Sprintf("%s-%d", name, n), Address: fmt.Sprintf("192.0.2.%d", n+1)}
	}
	rt := newRollout(t, name, 3, func(s *v1alpha1.HostConfigSpec) {
		s.Playbooks = play(0)
		s.Rollout = &v1alpha1.Rollout{MaxUnavailable: "1", Drain: drains}
		switch {
		case joins && kind == 0:
			s.KubeadmJoin = &v1alpha1.KubeadmJoin{}
		case joins && kind == 1:
			s.K3sJoin = &v1alpha1.K3sJoin{ServerURL: "https://k3s.example.com:6443"}
		case joins:
			s.RKE2Join = &v1alpha1.RKE2Join{ServerURL: "https://rke2.example.com:9345"}
		}
	})

	var did []string
	note := func(format string, args ...any) {
		did = append(did, rt.now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
	}
	fatal := func(format string, args ...any) {
		t.Helper()
		st := getHostConfig(t, name).Status
		t.Fatalf("%s\nstatus: %+v\nruns: %+v\nbefore that:\n%s", fmt.Sprintf(format, args...), st, runsOf(getHostConfig(t, name)), strings.Join(did, "\n"))
	}
	must := func(err error) {
		t.Helper()
		if client.IgnoreNotFound(err) != nil {
			fatal("%v", err)
		}
	}
	change := func(f func(*v1alpha1.HostConfig)) {
		hc := getHostConfig(t, name)
		f(hc)
		must(k8sClient.Update(ctx, hc))
	}

	trouble := 0
	flaky := flakyClient{k8sClient, func(what string, obj any) (error, error) {
		if rnd.IntN(100) >= trouble {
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
	restart := func() {
		rt.r = hostConfigReconciler()
		rt.r.Now = func() time.Time { return rt.now }
		rt.r.Client, rt.r.Reader = flaky, flaky
		if version != "" {
			rt.r.ServerVersion = func() (string, error) { return version, nil }
		}
		if drains {
			rt.r.DrainTimeout, rt.r.PodName = DefaultDrainTimeout, "operator-0"
		}
	}
	restart()

	// What Ansible has done.
	type run struct {
		hosts []string
		text  string
		ends  time.Time
	}
	active := map[types.UID]run{}
	has := map[string]string{}    // host → its configuration
	works := map[string]bool{}    // hosts that the operator knows to have worked before the current run
	byHand := map[string]bool{}   // nodes that somebody cordoned
	finished, badRuns := 0, false // how many runs have ended, and whether they fail
	ofRun := client.MatchingLabels{hostConfigLabel: name}
	nodes := func() []corev1.Node {
		var list, mine corev1.NodeList
		must(k8sClient.List(ctx, &list))
		for _, n := range list.Items {
			if strings.HasPrefix(n.Name, name+"-") {
				mine.Items = append(mine.Items, n)
			}
		}
		return mine.Items
	}

	// tick lets Kubernetes and the Jobs go on.
	tick := func() {
		hc := getHostConfig(t, name)
		var jobs batchv1.JobList
		must(k8sClient.List(ctx, &jobs, client.InNamespace(testNamespace), ofRun))
		there := map[types.UID]bool{}
		for _, j := range jobs.Items {
			if !metav1.IsControlledBy(&j, hc) || j.DeletionTimestamp != nil { // the garbage collector's
				j.Finalizers = nil
				must(k8sClient.Update(ctx, &j))
				must(k8sClient.Delete(ctx, &j, client.GracePeriodSeconds(0), client.PropagationPolicy(metav1.DeletePropagationBackground)))
				must(k8sClient.DeleteAllOf(ctx, &corev1.Pod{}, client.InNamespace(testNamespace), client.MatchingLabels{batchv1.JobNameLabel: j.Name}, client.GracePeriodSeconds(0)))
				continue
			}
			there[j.UID] = true
			if done, _ := jobFinished(&j); done {
				continue
			}
			if _, known := active[j.UID]; !known {
				var files corev1.Secret
				if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: testNamespace, Name: j.Name}, &files); err != nil {
					fatal("Job %s has no files: %v", j.Name, err)
				}
				r := run{ends: rt.now.Add(time.Duration(rnd.IntN(240)) * time.Second)}
				for _, data := range files.Data {
					if s := chaosText.FindString(string(data)); s != "" {
						r.text = s
					}
				}
				for _, s := range runsOf(hc) {
					if s.JobName != j.Name {
						continue
					}
					r.hosts = s.Hosts
					var token corev1.Secret
					if !joins {
						continue
					}
					if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: tokenSecretName(s.BootstrapTokenID)}, &token); err != nil {
						fatal("Job %s has no token: %v", j.Name, err)
					}
					if !bytes.Contains(files.Data["join.json"], token.Data["token-secret"]) || string(token.Data["auth-extra-groups"]) != group {
						fatal("Job %s has another token than %s", j.Name, token.Name)
					}
				}
				note("Job %s starts on %v with %s", j.Name, r.hosts, r.text)
				taken := 0 // from hosts that worked
				for id, other := range active {
					for _, h := range other.hosts {
						if there[id] && slices.Contains(r.hosts, h) {
							fatal("%s is in two runs", h)
						}
					}
				}
				for _, h := range r.hosts {
					if works[h] && has[h] != r.text {
						taken++
					}
				}
				if taken > 1 {
					fatal("%d hosts that worked are changed at once", taken)
				}
				active[j.UID] = r
			}
			r := active[j.UID]
			if rt.now.Before(r.ends) {
				continue
			}
			var out strings.Builder
			ok := true
			for _, h := range r.hosts {
				switch {
				case badRuns && rnd.IntN(2) == 0:
					ok = false
					fmt.Fprintln(&out, h, []string{"failed Break it", "unreachable"}[rnd.IntN(2)])
				case badRuns && rnd.IntN(4) == 0:
					ok = false // no result
				default:
					fmt.Fprintln(&out, h, "ok")
					has[h] = r.text
				}
			}
			note("Job %s ends: %q", j.Name, out.String())
			finishJob(t, j.Name, out.String(), ok)
			finished++
			delete(active, j.UID)
			for _, h := range r.hosts {
				if joins && has[h] != "" {
					node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: h}}
					if k8sClient.Get(ctx, client.ObjectKeyFromObject(node), node) != nil {
						create(t, node)
						nodeReadyIs(t, h, corev1.ConditionTrue)
					}
				}
			}
		}
		for id := range active {
			if !there[id] {
				delete(active, id) // deleted by hand: its pod is gone as well
			}
		}
		var secrets corev1.SecretList
		must(k8sClient.List(ctx, &secrets, ofRun))
		for _, s := range secrets.Items {
			if !metav1.IsControlledBy(&s, hc) {
				must(k8sClient.Delete(ctx, &s))
			}
		}
	}
	states := ""
	pass := func() {
		tick()
		listed := map[string]bool{}
		for _, h := range getHostConfig(t, name).Status.Hosts {
			listed[h.Name] = true
			if h.State != v1alpha1.HostRunning {
				works[h.Name] = h.State != v1alpha1.HostFailed && h.ConfigHash != ""
			}
		}
		for h := range works {
			works[h] = works[h] && listed[h]
		}
		if err := reconcileOnce(t, rt.r, name); err != nil {
			note("pass: %.200v", err)
		}
		rt.now = rt.now.Add(time.Duration(5+rnd.IntN(56)) * time.Second)
		hc := getHostConfig(t, name)
		if s := strings.ReplaceAll(hostStates(hc), name+"-", ""); s != states {
			states = s
			note("hosts: %s", s)
		}
	}

	for range 80 {
		n := rnd.IntN(4)
		id := host(n)
		switch rnd.IntN(16) {
		case 0, 1:
			c := rnd.IntN(3)
			note("configuration %d", c)
			change(func(hc *v1alpha1.HostConfig) { hc.Spec.Playbooks = play(c) })
		case 2, 3:
			change(func(hc *v1alpha1.HostConfig) {
				i := slices.IndexFunc(hc.Spec.Hosts, func(h v1alpha1.Host) bool { return h.Name == id.Name })
				if i < 0 {
					note("host %d is added", n)
					hc.Spec.Hosts = append(hc.Spec.Hosts, id)
				} else if len(hc.Spec.Hosts) > 1 {
					note("host %d is removed", n)
					hc.Spec.Hosts = slices.Delete(hc.Spec.Hosts, i, i+1)
				}
			})
		case 4, 5:
			trouble = []int{0, 5, 20, 100}[rnd.IntN(4)]
			note("%d %% of the calls fail", trouble)
		case 6:
			badRuns = !badRuns
			note("bad runs: %v", badRuns)
		case 7:
			note("the operator restarts")
			restart()
		case 8:
			var jobs batchv1.JobList
			must(k8sClient.List(ctx, &jobs, client.InNamespace(testNamespace), ofRun))
			if len(jobs.Items) > 0 {
				j := &jobs.Items[rnd.IntN(len(jobs.Items))]
				note("Job %s is deleted by hand", j.Name)
				must(k8sClient.Delete(ctx, j, client.PropagationPolicy(metav1.DeletePropagationBackground)))
				must(k8sClient.DeleteAllOf(ctx, &corev1.Pod{}, client.InNamespace(testNamespace), client.MatchingLabels{batchv1.JobNameLabel: j.Name}, client.GracePeriodSeconds(0)))
				tick()
			}
		case 9:
			paused := rnd.IntN(3) == 0
			note("paused: %v", paused)
			change(func(hc *v1alpha1.HostConfig) {
				hc.Annotations = map[string]string{v1alpha1.PausedAnnotation: fmt.Sprint(paused)}
			})
		case 10:
			for _, node := range nodes() {
				if node.Name == id.Name {
					to := corev1.ConditionTrue
					if isNodeReady(&node) {
						to = corev1.ConditionUnknown
					}
					note("node %d is ready: %s", n, to)
					nodeReadyIs(t, node.Name, to)
				}
			}
		case 11:
			for _, node := range nodes() {
				if node.Name == id.Name && node.Annotations[drainedForAnnotation] == "" {
					node.Spec.Unschedulable = !node.Spec.Unschedulable
					byHand[node.Name] = node.Spec.Unschedulable
					note("somebody cordons node %d: %v", n, node.Spec.Unschedulable)
					update(t, &node)
				}
			}
		case 12:
			note("the HostConfig is created again")
			hc := getHostConfig(t, name)
			must(k8sClient.Delete(ctx, hc))
			if rnd.IntN(2) == 0 {
				_ = reconcileOnce(t, rt.r, name)
			}
			fresh := &v1alpha1.HostConfig{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: hc.Spec}
			create(t, fresh)
		}
		pass()
	}

	note("calm")
	trouble, badRuns = 0, false
	change(func(hc *v1alpha1.HostConfig) { hc.Annotations = nil })
	for _, node := range nodes() {
		nodeReadyIs(t, node.Name, corev1.ConditionTrue)
	}
	for range 150 {
		pass()
	}
	hc := getHostConfig(t, name)
	want := chaosText.FindString(hc.Spec.Playbooks[0].Inline)
	for _, h := range hc.Spec.Hosts {
		i := slices.IndexFunc(hc.Status.Hosts, func(s v1alpha1.HostStatus) bool { return s.Name == h.Name })
		if i < 0 || hc.Status.Hosts[i].State != v1alpha1.HostConfigured || has[h.Name] != want {
			fatal("%s has %q, want %q", h.Name, has[h.Name], want)
		}
	}
	if c := condition(t, hc.Status.Conditions, "Ready"); c.Status != metav1.ConditionTrue || len(hc.Status.Hosts) != len(hc.Spec.Hosts) {
		fatal("Ready = %s: %s, with %d hosts", c.Reason, c.Message, len(hc.Status.Hosts))
	}
	for _, node := range nodes() {
		if node.Spec.Unschedulable != byHand[node.Name] || node.Annotations[drainedForAnnotation] != "" {
			fatal("node %s is cordoned: %v, by hand: %v, annotations %v", node.Name, node.Spec.Unschedulable, byHand[node.Name], node.Annotations)
		}
	}
	var secrets corev1.SecretList
	must(k8sClient.List(ctx, &secrets, ofRun))
	for _, s := range secrets.Items {
		fatal("Secret %s/%s is left", s.Namespace, s.Name)
	}
	before := finished
	for range 40 {
		pass()
	}
	if finished != before {
		fatal("%d more runs although nothing changed", finished-before)
	}
}
