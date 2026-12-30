package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// rolloutTest drives a HostConfig with spec.rollout, with its own clock.
type rolloutTest struct {
	t    *testing.T
	r    *HostConfigReconciler
	name string
	now  time.Time
}

func newRollout(t *testing.T, name string, hosts int, mutate func(*v1alpha1.HostConfigSpec)) *rolloutTest {
	t.Helper()
	hc := newHostConfig(name, func(s *v1alpha1.HostConfigSpec) {
		s.Hosts = nil
		for i := range hosts {
			s.Hosts = append(s.Hosts, v1alpha1.Host{Name: fmt.Sprintf("%s-%d", name, i), Address: fmt.Sprintf("192.0.2.%d", i+1)})
		}
		mutate(s)
	})
	create(t, hc)
	createSSHSecret(t, hc)
	rt := &rolloutTest{t: t, r: hostConfigReconciler(), name: name, now: time.Now()}
	rt.r.Now = func() time.Time { return rt.now }
	return rt
}

// change writes another playbook.
func (rt *rolloutTest) change(text string) {
	rt.t.Helper()
	hc := getHostConfig(rt.t, rt.name)
	hc.Spec.Playbooks = []v1alpha1.Playbook{{Inline: "- hosts: all\n  tasks: [] # " + text + "\n"}}
	if err := k8sClient.Update(context.Background(), hc); err != nil {
		rt.t.Fatal(err)
	}
}

// run makes a pass and wants a run of these hosts, by their numbers; none for "".
func (rt *rolloutTest) run(want string) *v1alpha1.HostConfig {
	rt.t.Helper()
	hc := runHostConfig(rt.t, rt.r, rt.name)
	var got []string
	if run := hc.Status.CurrentRun; run != nil {
		for _, h := range run.Hosts {
			got = append(got, strings.TrimPrefix(h, rt.name+"-"))
		}
	}
	if s := strings.Join(got, ","); s != want {
		rt.t.Fatalf("the run has %q, want %q; hosts: %+v", s, want, hc.Status.Hosts)
	}
	return hc
}

// finish ends the current run; the hosts whose numbers are in failed failed.
func (rt *rolloutTest) finish(failed string) {
	rt.t.Helper()
	run := getHostConfig(rt.t, rt.name).Status.CurrentRun
	var out strings.Builder
	for _, h := range run.Hosts {
		result := "ok"
		if n := strings.TrimPrefix(h, rt.name+"-"); failed != "" && strings.Contains(failed, n) {
			result = "failed Break it"
		}
		fmt.Fprintln(&out, h, result)
	}
	finishJob(rt.t, run.JobName, out.String(), failed == "")
}

func (rt *rolloutTest) node(n int, ready corev1.ConditionStatus) {
	rt.t.Helper()
	ctx := context.Background()
	name := fmt.Sprintf("%s-%d", rt.name, n)
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
	if err := k8sClient.Get(ctx, types.NamespacedName{Name: name}, node); err != nil {
		create(rt.t, node)
	}
	node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}
	if err := k8sClient.Status().Update(ctx, node); err != nil {
		rt.t.Fatal(err)
	}
}

func rollout(most string) func(*v1alpha1.HostConfigSpec) {
	return func(s *v1alpha1.HostConfigSpec) { s.Rollout = &v1alpha1.Rollout{MaxUnavailable: most} }
}

func TestRolloutInSteps(t *testing.T) {
	rt := newRollout(t, "roll", 5, rollout("30%")) // 2 of 5
	rt.run("0,1,2,3,4")                            // new hosts don't wait
	rt.finish("")
	if hc := rt.run(""); hc.Status.Summary != "5/5" {
		t.Fatalf("summary = %s", hc.Status.Summary)
	}

	rt.change("two")
	hc := rt.run("0,1")
	if m := hc.Status.Hosts[4].Message; m != waitingForTurn {
		t.Errorf("message of a waiting host = %q", m)
	}
	rt.finish("")
	// A new host joins the next step, and takes nothing from it
	hc = getHostConfig(t, "roll")
	hc.Spec.Hosts = append(hc.Spec.Hosts, v1alpha1.Host{Name: "roll-5", Address: "192.0.2.6"})
	if err := k8sClient.Update(context.Background(), hc); err != nil {
		t.Fatal(err)
	}
	rt.run("2,3,5")
	rt.finish("")
	rt.run("4")
	rt.finish("")
	if hc = rt.run(""); hc.Status.Summary != "6/6" || hc.Status.Runs != 4 {
		t.Fatalf("summary = %s after %d runs", hc.Status.Summary, hc.Status.Runs)
	}
}

func TestRolloutStopsWhenAHostFails(t *testing.T) {
	rt := newRollout(t, "stop", 4, rollout(""))
	rt.run("0,1,2,3")
	rt.finish("")
	rt.run("")

	rt.change("broken")
	rt.run("0")
	rt.finish("0")
	hc := rt.run("")
	if c := condition(t, hc.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonHostFailed || !strings.Contains(c.Message, "3 host(s) keep their earlier configuration") {
		t.Fatalf("condition = %+v", c)
	}
	if hostStates(hc) != "stop-0=Failed stop-1=Pending stop-2=Pending stop-3=Pending" {
		t.Fatalf("hosts = %s", hostStates(hc))
	}
	// Only the failed one is tried again
	rt.now = rt.now.Add(hostRetry)
	rt.run("0")
	rt.finish("0")
	rt.run("")

	// Taken back: the others have that configuration already
	rt.change("broken")
	hc = getHostConfig(t, "stop")
	hc.Spec.Playbooks[0].Inline = "- hosts: all\n  tasks: []\n"
	if err := k8sClient.Update(context.Background(), hc); err != nil {
		t.Fatal(err)
	}
	if hc = rt.run("0"); hostStates(hc) != "stop-0=Running stop-1=Configured stop-2=Configured stop-3=Configured" {
		t.Fatalf("hosts = %s", hostStates(hc))
	}
	rt.finish("")
	rt.run("")

	// Another broken change, then a repaired one: it must work on the failed host first
	rt.change("broken again")
	rt.run("0")
	rt.finish("0")
	rt.run("")
	rt.change("repaired")
	hc = rt.run("0")
	if m := hc.Status.Hosts[1].Message; !strings.Contains(m, "the last run failed on stop-0") {
		t.Errorf("message of a waiting host = %q", m)
	}
	rt.finish("")
	rt.run("1")
	rt.finish("")
	rt.run("2")

	// A change during a run counts when it's over, and without spec.rollout all go at once
	rt.change("later")
	rt.run("2")
	hc = getHostConfig(t, "stop")
	hc.Spec.Rollout = nil
	if err := k8sClient.Update(context.Background(), hc); err != nil {
		t.Fatal(err)
	}
	rt.finish("")
	rt.run("0,1,2,3")
}

func TestRolloutWaitsForNodes(t *testing.T) {
	createClusterInfo(t)
	rt := newRollout(t, "nodes", 4, func(s *v1alpha1.HostConfigSpec) {
		s.Rollout = &v1alpha1.Rollout{MaxUnavailable: "2"}
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{}
	})
	rt.run("0,1,2,3")
	rt.finish("")
	rt.run("")
	for i := range 4 {
		rt.node(i, corev1.ConditionTrue)
	}
	rt.now = rt.now.Add(rolloutSettle)
	rt.node(3, corev1.ConditionFalse)

	// 3 isn't available anyway, so it comes first, and leaves room for one more
	rt.change("two")
	rt.run("0,3")
	rt.finish("")
	// Kubernetes may not have noticed yet that a kubelet stopped
	hc := rt.run("")
	if c := condition(t, hc.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonRollingOut || !strings.HasPrefix(c.Message, "2 of 4 host(s) wait") || !strings.Contains(c.Message, "nodes-0, nodes-3") {
		t.Fatalf("condition = %+v", c)
	}
	rt.now = rt.now.Add(rolloutSettle)
	rt.node(0, corev1.ConditionUnknown)
	rt.run("") // both are down now
	rt.node(3, corev1.ConditionTrue)
	rt.run("1")
	rt.finish("")
	rt.run("")
	rt.now = rt.now.Add(rolloutSettle)
	rt.run("2")
	rt.finish("")
	rt.node(0, corev1.ConditionTrue)
	if hc = rt.run(""); hc.Status.Summary != "4/4" {
		t.Fatalf("summary = %s", hc.Status.Summary)
	}
}

func TestRolloutValidation(t *testing.T) {
	for most, ok := range map[string]bool{"1": true, "100%": true, "5%": true, "0": false, "0%": false, "101%": false, "-1": false, "all": false} {
		hc := newHostConfig("roll-valid", rollout(most))
		err := k8sClient.Create(context.Background(), hc)
		if (err == nil) != ok {
			t.Errorf("maxUnavailable %q: %v", most, err)
		}
		if err == nil {
			if derr := k8sClient.Delete(context.Background(), hc); derr != nil {
				t.Fatal(derr)
			}
		}
	}
}
