package controller

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/controller-runtime/pkg/event"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func TestChooseLatest(t *testing.T) {
	const day = 24 * time.Hour
	now := time.Now().Truncate(time.Second)
	waits := func(v string, d time.Duration) v1alpha1.WaitingVersion {
		return v1alpha1.WaitingVersion{Version: v, Since: metav1.NewTime(now.Add(-d))}
	}
	list := func(w ...v1alpha1.WaitingVersion) []v1alpha1.WaitingVersion { return w }
	for _, tc := range []struct {
		name    string
		before  v1alpha1.KubernetesVersions
		patches []int
		server  string // 1.36.0 when empty
		minAge  time.Duration
		want    string
		waiting []v1alpha1.WaitingVersion
	}{
		{name: "first look", patches: []int{0, 7, 8}, want: "1.36.7", waiting: list(waits("1.36.8", 0))},
		{name: "first look, no waiting", patches: []int{0, 7, 8}, minAge: -1, want: "1.36.8"},
		{name: "first look, only one", patches: []int{0}, want: "1.36.0"},
		{name: "first look, the cluster has the newest", patches: []int{0, 7, 8}, server: "1.36.8", want: "1.36.8"},
		{name: "nothing new", before: v1alpha1.KubernetesVersions{Version: "1.36.8"}, patches: []int{7, 8}, want: "1.36.8"},
		{name: "a new one", before: v1alpha1.KubernetesVersions{Version: "1.36.8"}, patches: []int{7, 8, 9}, want: "1.36.8", waiting: list(waits("1.36.9", 0))},
		{name: "still waiting", before: v1alpha1.KubernetesVersions{Version: "1.36.8", Waiting: list(waits("1.36.9", 6*day))}, patches: []int{8, 9}, want: "1.36.8", waiting: list(waits("1.36.9", 6*day))},
		{name: "old enough", before: v1alpha1.KubernetesVersions{Version: "1.36.8", Waiting: list(waits("1.36.9", 7*day))}, patches: []int{8, 9}, want: "1.36.9"},
		{name: "an even newer one doesn't start the wait again", before: v1alpha1.KubernetesVersions{Version: "1.36.8", Waiting: list(waits("1.36.9", 7*day))}, patches: []int{8, 9, 10}, want: "1.36.9", waiting: list(waits("1.36.10", 0))},
		{name: "withdrawn while waiting", before: v1alpha1.KubernetesVersions{Version: "1.36.8", Waiting: list(waits("1.36.9", 7*day))}, patches: []int{7, 8}, want: "1.36.8"},
		{name: "withdrawn while in use", before: v1alpha1.KubernetesVersions{Version: "1.36.8"}, patches: []int{6, 7, 9}, want: "1.36.7", waiting: list(waits("1.36.9", 0))},
		{name: "never back", before: v1alpha1.KubernetesVersions{Version: "1.36.8"}, patches: []int{0, 7, 8}, minAge: 90 * day, want: "1.36.8"},
		{name: "the cluster is ahead", before: v1alpha1.KubernetesVersions{Version: "1.36.8", Waiting: list(waits("1.36.9", day))}, patches: []int{8, 9, 10}, server: "1.36.9", want: "1.36.9", waiting: list(waits("1.36.10", 0))},
		{name: "another minor version", before: v1alpha1.KubernetesVersions{Version: "1.36.8", Waiting: list(waits("1.36.9", 30*day))}, patches: []int{0, 1, 2}, server: "1.37.0", want: "1.37.1", waiting: list(waits("1.37.2", 0))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.minAge == 0 {
				tc.minAge = defaultMinAge
			}
			if tc.server == "" {
				tc.server = "1.36.0"
			}
			st := tc.before
			chooseLatest(&st, tc.patches, version.MustParseGeneric(tc.server), now, max(tc.minAge, 0))
			if st.Version != tc.want || !slices.Equal(st.Waiting, tc.waiting) {
				t.Errorf("version %s, waiting %v; want %s, %v", st.Version, st.Waiting, tc.want, tc.waiting)
			}
			if st.CheckedAt == nil || !st.CheckedAt.Time.Equal(now) {
				t.Errorf("checkedAt = %v, want now", st.CheckedAt)
			}
		})
	}
}

// fakeVersions answers with these patch versions, or with an error.
type fakeVersions struct {
	patches []int
	err     error
	asked   int
}

func (f *fakeVersions) Patches(context.Context, uint, uint) ([]int, error) {
	f.asked++
	return f.patches, f.err
}

func TestFollowLatest(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	server := "v1.36.0"
	index := &fakeVersions{patches: []int{0, 1, 2}}
	r := hostConfigReconciler()
	r.Now = func() time.Time { return now }
	r.ServerVersion = func() (string, error) { return server, nil }
	r.KubernetesVersions, r.CheckInterval = index, 24*time.Hour
	hc := versionedConfig("latest", &v1alpha1.NodeVersions{Kubernetes: v1alpha1.LatestPatch})
	hc.UID = "latest"
	check := func(step, want string, asked int, message string) {
		t.Helper()
		r.followLatest(context.Background(), hc)
		st := hc.Status.KubernetesVersions
		if st == nil {
			t.Fatalf("%s: no status", step)
		}
		if st.Version != want || index.asked != asked || (message == "") != (st.Message == "") || !strings.Contains(st.Message, message) {
			t.Fatalf("%s: version %q, asked %d times, message %q; want %q, %d, %q", step, st.Version, index.asked, st.Message, want, asked, message)
		}
	}
	index.err = errors.New("no way out")
	check("first look fails", "", 1, "no way out")
	index.err = nil
	check("first look", "1.36.1", 2, "")
	check("right after", "1.36.1", 2, "")
	now = now.Add(24 * time.Hour)
	index.patches = []int{0, 1, 2, 3}
	check("a day later", "1.36.1", 3, "")
	now = now.Add(24 * time.Hour)
	index.err = errors.New("no way out")
	check("a failing check changes nothing", "1.36.1", 4, "no way out")
	index.err = nil
	check("it works again", "1.36.1", 5, "")
	now = now.Add(5*24*time.Hour - time.Second)
	hc.Status.KubernetesVersions.CheckedAt.Time = now
	check("a second too early", "1.36.1", 5, "")
	now = now.Add(time.Second)
	check("old enough, without waiting for the next check", "1.36.2", 6, "")
	hc.Spec.KubeadmJoin.Versions.MinAge = &metav1.Duration{}
	check("no waiting any more", "1.36.3", 7, "")

	hc.Annotations = map[string]string{v1alpha1.PausedAnnotation: "true"}
	now = now.Add(48 * time.Hour)
	check("paused", "1.36.3", 7, "")
	hc.Annotations = nil
	check("goes on", "1.36.3", 8, "")

	// Two API servers of a control plane that is upgraded take turns.
	index.patches = []int{0, 1, 2, 3, 4}
	for range 5 {
		server = "v1.37.0"
		check("one of them is upgraded", "1.36.3", 8, "waiting until")
		now = now.Add(4 * time.Minute)
		server = "v1.36.0"
		check("the other isn't", "1.36.3", 8, "")
		now = now.Add(4 * time.Minute)
	}
	server = "v1.37.0"
	check("all are upgraded", "1.36.3", 8, "waiting until")
	now = now.Add(versionSettle)
	check("for a while", "1.37.4", 9, "")
	server = "v1.37.9"
	index.patches = []int{4, 9, 10}
	hc.Spec.KubeadmJoin.Versions.MinAge = nil
	check("the control plane goes ahead", "1.37.9", 10, "")

	r.KubernetesVersions = nil
	now = now.Add(48 * time.Hour)
	check("turned off", "1.37.9", 10, "kubernetesVersions.check")
	hc.Spec.KubeadmJoin.Versions.Kubernetes = v1alpha1.SameAsCluster
	if r.followLatest(context.Background(), hc); hc.Status.KubernetesVersions != nil {
		t.Errorf("status = %+v after Latest is gone", hc.Status.KubernetesVersions)
	}
}

// The whole way through the API server: no run starts without a version, and then hosts get it.
func TestLatestJoins(t *testing.T) {
	const name = "latest-joins"
	index := &fakeVersions{err: errors.New("no way out")}
	r := hostConfigReconciler()
	r.KubernetesVersions, r.CheckInterval = index, time.Hour
	hc := newHostConfig(name, func(s *v1alpha1.HostConfigSpec) {
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{Versions: &v1alpha1.NodeVersions{Kubernetes: v1alpha1.LatestPatch, MinAge: &metav1.Duration{Duration: 48 * time.Hour}}}
	})
	create(t, hc)
	createSSHSecret(t, hc)
	createClusterInfo(t)
	got := runHostConfig(t, r, name)
	ready := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady)
	if ready == nil || ready.Reason != v1alpha1.ReasonJoinNotPossible || !strings.Contains(ready.Message, "no way out") {
		t.Fatalf("condition = %+v, want it to say why no version is known", ready)
	}
	index.err, index.patches = nil, []int{1, 4, 5}
	got = runHostConfig(t, r, name)
	st := got.Status.KubernetesVersions
	if st == nil || st.Version != "1.36.4" || len(st.Waiting) != 1 || st.Waiting[0].Version != "1.36.5" || st.Message != "" {
		t.Fatalf("status = %+v, want 1.36.4, and 1.36.5 waiting", st)
	}
	if k, _, err := nodeVersions(got, version.MustParseGeneric("1.36.0")); err != nil || k != "1.36.4" {
		t.Errorf("hosts get %q, %v; want 1.36.4", k, err)
	}
	if ready := meta.FindStatusCondition(got.Status.Conditions, v1alpha1.ConditionReady); ready.Reason == v1alpha1.ReasonJoinNotPossible || got.Status.CurrentRun == nil {
		t.Errorf("condition = %+v, run = %v; want a run", ready, got.Status.CurrentRun)
	}
}

// A pool looks again when Latest stands for another version.
func TestPoolCaresForLatest(t *testing.T) {
	was := versionedConfig("x", &v1alpha1.NodeVersions{Kubernetes: v1alpha1.LatestPatch})
	is := was.DeepCopy()
	is.Status.KubernetesVersions = &v1alpha1.KubernetesVersions{Version: "1.36.4"}
	if !poolCares.Update(event.UpdateEvent{ObjectOld: was, ObjectNew: is}) {
		t.Error("a new version doesn't matter to the pool")
	}
	checked := is.DeepCopy()
	checked.Status.KubernetesVersions.CheckedAt = &metav1.Time{Time: time.Now()}
	if poolCares.Update(event.UpdateEvent{ObjectOld: is, ObjectNew: checked}) {
		t.Error("a check without a new version matters to the pool")
	}
}
