package controller

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// addHosts lists more hosts in a HostConfig, by the last number of their address.
func addHosts(t *testing.T, name string, ids ...int) {
	t.Helper()
	hc := getHostConfig(t, name)
	for _, id := range ids {
		hc.Spec.Hosts = append(hc.Spec.Hosts, v1alpha1.Host{Name: fmt.Sprintf("h%d", id), Address: fmt.Sprintf("192.0.2.%d", id)})
	}
	if err := k8sClient.Update(context.Background(), hc); err != nil {
		t.Fatal(err)
	}
}

func startHostConfig(t *testing.T, r *HostConfigReconciler, name string, mutate func(*v1alpha1.HostConfigSpec)) {
	t.Helper()
	hc := newHostConfig(name, func(s *v1alpha1.HostConfigSpec) {
		s.Hosts = []v1alpha1.Host{{Name: "h1", Address: "192.0.2.1"}}
		if mutate != nil {
			mutate(s)
		}
	})
	createSSHSecret(t, hc)
	create(t, hc)
	wantRuns(t, runHostConfig(t, r, name), "1:h1")
}

// wantRuns compares the runs in progress, each as its number and its hosts.
func wantRuns(t *testing.T, hc *v1alpha1.HostConfig, want ...string) {
	t.Helper()
	var got []string
	for _, run := range runsOf(hc) {
		got = append(got, run.JobName[strings.LastIndex(run.JobName, "-")+1:]+":"+strings.Join(run.Hosts, ","))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("runs = %q, want %q; hosts: %s", got, want, hostStates(hc))
	}
	if (hc.Status.CurrentRun == nil) != (len(want) == 0) {
		t.Fatalf("currentRun = %+v, want one as long as there are runs", hc.Status.CurrentRun)
	}
}

func jobs(t *testing.T, hostConfig string) int {
	t.Helper()
	var list batchv1.JobList
	if err := k8sClient.List(context.Background(), &list, client.InNamespace(testNamespace), client.MatchingLabels{hostConfigLabel: hostConfig}); err != nil {
		t.Fatal(err)
	}
	return len(list.Items)
}

func TestHostConfigRunsForNewHosts(t *testing.T) {
	createClusterInfo(t)
	r := hostConfigReconciler()
	startHostConfig(t, r, "runs", func(s *v1alpha1.HostConfigSpec) { s.KubeadmJoin = &v1alpha1.KubeadmJoin{} })
	addHosts(t, "runs", 2, 3)
	wantRuns(t, runHostConfig(t, r, "runs"), "1:h1", "2:h2,h3")
	addHosts(t, "runs", 4)
	runHostConfig(t, r, "runs")
	addHosts(t, "runs", 5)
	got := runHostConfig(t, r, "runs")
	wantRuns(t, got, "1:h1", "2:h2,h3", "3:h4") // h5 waits: three are the most
	if c := condition(t, got.Status.Conditions, "Ready"); !strings.Contains(c.Message, "hostconfig-runs-1") || !strings.Contains(c.Message, "hostconfig-runs-3") {
		t.Errorf("message = %q, want all runs", c.Message)
	}
	tokens := map[string]string{}
	for _, run := range runsOf(got) {
		tokens[run.JobName] = tokenSecretName(run.BootstrapTokenID)
		if !secretExists(t, metav1.NamespaceSystem, tokens[run.JobName]) {
			t.Errorf("%s has no bootstrap token", run.JobName)
		}
	}
	if len(tokens) != 3 {
		t.Fatalf("tokens = %v, want one for each run", tokens)
	}

	// The one in the middle ends first, and h5 takes its place.
	finishJob(t, "hostconfig-runs-2", "h2 ok\nh3 failed x\n", false)
	got = runHostConfig(t, r, "runs")
	wantRuns(t, got, "1:h1", "3:h4", "4:h5")
	if s := hostStates(got); s != "h1=Running h2=Configured h3=Failed h4=Running h5=Running" {
		t.Errorf("hosts: %s", s)
	}
	if secretExists(t, metav1.NamespaceSystem, tokens["hostconfig-runs-2"]) || secretExists(t, testNamespace, "hostconfig-runs-2") {
		t.Error("the Secrets of the run that ended are still there")
	}
	if !secretExists(t, metav1.NamespaceSystem, tokens["hostconfig-runs-1"]) || !secretExists(t, metav1.NamespaceSystem, tokens["hostconfig-runs-3"]) {
		t.Error("a run that goes on lost its bootstrap token")
	}
	// Another replica takes over, and a Job is deleted by hand.
	r = hostConfigReconciler()
	policy := metav1.DeletePropagationBackground
	if err := k8sClient.Delete(context.Background(), &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "hostconfig-runs-3"}}, &client.DeleteOptions{PropagationPolicy: &policy}); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, runHostConfig(t, r, "runs"), "1:h1", "3:h4", "4:h5")
	if err := k8sClient.Get(context.Background(), types.NamespacedName{Namespace: testNamespace, Name: "hostconfig-runs-3"}, &batchv1.Job{}); err != nil {
		t.Errorf("the Job wasn't made again: %v", err)
	}
	if n := jobs(t, "runs"); n != 4 {
		t.Errorf("%d Jobs, want 4", n)
	}
	// The oldest ends: the next one becomes currentRun.
	finishJob(t, "hostconfig-runs-1", "h1 ok\n", true)
	wantRuns(t, runHostConfig(t, r, "runs"), "3:h4", "4:h5")
	finishJob(t, "hostconfig-runs-3", "h4 ok\n", true)
	finishJob(t, "hostconfig-runs-4", "h5 ok\n", true)
	got = runHostConfig(t, r, "runs")
	wantRuns(t, got)
	if s := hostStates(got); s != "h1=Configured h2=Configured h3=Failed h4=Configured h5=Configured" {
		t.Errorf("hosts: %s", s)
	}
}

// A change to hosts that were configured before needs all runs to end, and new hosts must not
// put that off for ever.
func TestHostConfigRunsLeaveRoomForChanges(t *testing.T) {
	r := hostConfigReconciler()
	startHostConfig(t, r, "runs-change", nil)
	finishJob(t, "hostconfig-runs-change-1", "h1 ok\n", true)
	wantRuns(t, runHostConfig(t, r, "runs-change"))
	addHosts(t, "runs-change", 2)
	wantRuns(t, runHostConfig(t, r, "runs-change"), "2:h2")
	hc := getHostConfig(t, "runs-change")
	hc.Spec.Playbooks[0].Inline = "- hosts: all\n  tasks: [] # changed\n"
	if err := k8sClient.Update(context.Background(), hc); err != nil {
		t.Fatal(err)
	}
	addHosts(t, "runs-change", 3)
	got := runHostConfig(t, r, "runs-change")
	wantRuns(t, got, "2:h2")
	if s := hostStates(got); s != "h1=Pending h2=Running h3=Pending" {
		t.Errorf("hosts: %s", s)
	}
	finishJob(t, "hostconfig-runs-change-2", "h2 ok\n", true)
	wantRuns(t, runHostConfig(t, r, "runs-change"), "3:h1,h2,h3")
}

// The API server drops a field that its CRD doesn't have. A run that it forgets must not start.
func TestHostConfigRunsWithOldCRD(t *testing.T) {
	r := hostConfigReconciler()
	updates := 0
	old, err := client.NewWithWatch(restConfig, client.Options{Scheme: k8sClient.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	r.Client = interceptor.NewClient(old, interceptor.Funcs{
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			hc, ok := obj.(*v1alpha1.HostConfig)
			if !ok {
				return errors.New("not a HostConfig")
			}
			updates++
			stored := hc.DeepCopy()
			stored.Status.MoreRuns = nil
			if err := c.SubResource(sub).Update(ctx, stored, opts...); err != nil {
				return err
			}
			hc.ResourceVersion = stored.ResourceVersion
			return nil
		},
	})
	startHostConfig(t, r, "runs-crd", nil)
	addHosts(t, "runs-crd", 2)
	got := runHostConfig(t, r, "runs-crd")
	wantRuns(t, got, "1:h1")
	if s := hostStates(got); s != "h1=Running h2=Pending" || jobs(t, "runs-crd") != 1 {
		t.Fatalf("hosts: %s, %d Jobs; want h2 to wait", s, jobs(t, "runs-crd"))
	}
	updates = 0
	runHostConfig(t, r, "runs-crd")
	if updates > 1 {
		t.Errorf("%d updates in a pass: it tries again and again", updates)
	}
	finishJob(t, "hostconfig-runs-crd-1", "h1 ok\n", true)
	got = runHostConfig(t, r, "runs-crd")
	if len(got.Status.MoreRuns) != 0 || got.Status.CurrentRun == nil || !slices.Equal(got.Status.CurrentRun.Hosts, []string{"h2"}) || jobs(t, "runs-crd") != 2 {
		t.Errorf("run = %+v, %d Jobs; want one for h2", got.Status.CurrentRun, jobs(t, "runs-crd"))
	}
}

// A host that is taken out and put back while its run goes on waits for that run, and then gets
// one of its own: it may be another machine.
func TestHostConfigRunsHostComesBack(t *testing.T) {
	r := hostConfigReconciler()
	const name = "runs-back"
	startHostConfig(t, r, name, nil)
	set := func(hosts ...v1alpha1.Host) {
		hc := getHostConfig(t, name)
		hc.Spec.Hosts = hosts
		update(t, hc)
	}
	other := v1alpha1.Host{Name: "h2", Address: "192.0.2.2"}
	set(other)
	wantRuns(t, runHostConfig(t, r, name), "1:h1", "2:h2")
	set(other, v1alpha1.Host{Name: "h1", Address: "192.0.2.9"})
	for range 2 {
		hc := runHostConfig(t, r, name)
		wantRuns(t, hc, "1:h1", "2:h2")
		if h := hc.Status.Hosts[1]; h.State != v1alpha1.HostPending || h.Message == "" {
			t.Fatalf("h1 = %s %q, want it to wait and say why", h.State, h.Message)
		}
	}
	finishJob(t, "hostconfig-"+name+"-1", "h1 ok\n", true)
	hc := runHostConfig(t, r, name)
	wantRuns(t, hc, "2:h2", "3:h1")
	if h := hc.Status.Hosts[1]; h.State != v1alpha1.HostRunning || h.Address != "192.0.2.9" || h.LastRunTime != nil {
		t.Fatalf("h1 = %+v, want a run of its own at its new address", h)
	}
}
