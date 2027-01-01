package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

func versionedConfig(name string, versions *v1alpha1.NodeVersions) *v1alpha1.HostConfig {
	return newHostConfig(name, func(s *v1alpha1.HostConfigSpec) {
		s.Hosts, s.Playbooks = nil, nil
		s.VMNodePoolRef = &v1alpha1.VMNodePoolReference{Name: name}
		s.KubeadmJoin = &v1alpha1.KubeadmJoin{Versions: versions}
	})
}

func TestPlainVersion(t *testing.T) {
	for in, want := range map[string]string{
		"v1.36.4": "1.36.4", "v1.36.4+k3s1": "1.36.4", "v1.37.0-rc.1": "1.37.0", "containerd://2.2.1": "2.2.1",
		"containerd://2.2.1-0ubuntu1~24.04.1": "2.2.1", "": "",
	} {
		if got := plainVersion(in); got != want {
			t.Errorf("plainVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOtherVersions(t *testing.T) {
	const name = "versions"
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	ago := func(d time.Duration) *metav1.Time { return &metav1.Time{Time: now.Add(-d)} }
	for vm, info := range map[string]corev1.NodeSystemInfo{
		"versions-old": {KubeletVersion: "v1.36.0", ContainerRuntimeVersion: "containerd://2.2.1"},
		"versions-new": {KubeletVersion: "v1.36.1", ContainerRuntimeVersion: "containerd://2.2.1-0ubuntu1"},
	} {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: vm, Labels: map[string]string{nodePoolLabel: name}}}
		create(t, node)
		node.Status.NodeInfo = info
		if err := k8sClient.Status().Update(ctx, node); err != nil {
			t.Fatal(err)
		}
	}
	hc := versionedConfig(name, nil)
	create(t, hc)
	exact := func(k, c string) *v1alpha1.NodeVersions { return &v1alpha1.NodeVersions{Kubernetes: k, Containerd: c} }
	cluster := exact(v1alpha1.SameAsCluster, "")
	latest := exact(v1alpha1.LatestPatch, "")
	seen := func(k, c string, d time.Duration) *v1alpha1.PoolNodeVersions {
		return &v1alpha1.PoolNodeVersions{Kubernetes: k, Containerd: c, Since: *ago(d)}
	}

	for _, tc := range []struct {
		name     string
		versions *v1alpha1.NodeVersions
		before   *v1alpha1.PoolNodeVersions
		change   func(p *pass)
		old, new string // of the two VMs: yes, no or ? when it can't be told
		since    time.Duration
	}{
		{name: "none", old: "no", new: "no", since: -1, before: seen("1.36.1", "", time.Hour)},
		{name: "exact, just set", versions: exact("1.36.1", ""), old: "yes", new: "no"},
		{name: "exact, an older one", versions: exact("1.36.0", ""), old: "no", new: "yes"},
		{name: "exact, as before", versions: exact("1.36.1", ""), before: seen("1.36.1", "", 30*time.Minute), old: "yes", new: "no", since: 30 * time.Minute},
		{name: "containerd", versions: exact("", "2.2.1"), old: "no", new: "no"},
		{name: "another containerd", versions: exact("1.36.1", "2.2.2"), old: "yes", new: "yes"},
		{name: "cluster, just seen", versions: cluster, old: "?", new: "no"},
		{name: "cluster, changed", versions: cluster, before: seen("1.36.0", "", time.Hour), old: "?", new: "no"},
		{name: "cluster, a while ago", versions: cluster, before: seen("1.36.1", "", versionSettle), old: "yes", new: "no", since: versionSettle},
		{name: "latest, just chosen", versions: latest, before: seen("1.36.0", "", time.Hour), old: "?", new: "no"},
		{name: "latest, a while ago", versions: latest, before: seen("1.36.1", "", versionSettle), old: "yes", new: "no", since: versionSettle},
		{name: "another minor version", versions: exact("1.35.1", ""), old: "?", new: "?", since: -1},
		{name: "no server version", versions: cluster, before: seen("1.36.1", "", time.Hour), old: "?", new: "?", since: time.Hour,
			change: func(p *pass) { p.ServerVersion = func() (string, error) { return "", errors.New("down") } }},
		{name: "nodes can't be read", versions: exact("1.36.1", ""), before: seen("1.36.1", "", time.Hour), old: "?", new: "?", since: time.Hour,
			change: func(p *pass) { p.Reader = failingLists{k8sClient} }},
		{name: "cluster, created while it changed", versions: cluster, before: seen("1.36.1", "", 2*time.Hour+5*time.Minute), old: "yes", new: "no", since: 2*time.Hour + 5*time.Minute},
		{name: "latest, created while it changed", versions: latest, before: seen("1.36.1", "", 2*time.Hour+5*time.Minute), old: "yes", new: "no", since: 2*time.Hour + 5*time.Minute},
		{name: "cluster, created later", versions: cluster, before: seen("1.36.1", "", 2*time.Hour+versionSettle), old: "no", new: "no", since: 2*time.Hour + versionSettle},
		{name: "exact, created soon after", versions: exact("1.36.1", ""), before: seen("1.36.1", "", 2*time.Hour+5*time.Minute), old: "no", new: "no", since: 2*time.Hour + 5*time.Minute},
		{name: "created since, and has another all the same", versions: exact("1.36.1", ""), before: seen("1.36.1", "", 3*time.Hour), old: "no", new: "no", since: 3 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hc.Spec.KubeadmJoin.Versions = tc.versions
			update(t, hc)
			hc.Status.KubernetesVersions = &v1alpha1.KubernetesVersions{Version: "1.36.1"}
			if err := k8sClient.Status().Update(ctx, hc); err != nil {
				t.Fatal(err)
			}
			np := validVMNodePool(name, "c")
			np.Status.NodeVersions = tc.before
			np.Status.VMs = []v1alpha1.VMStatus{
				{Name: "versions-old", CreatedAt: ago(2 * time.Hour)}, {Name: "versions-new", CreatedAt: ago(2 * time.Hour)}, {Name: "versions-none", CreatedAt: ago(2 * time.Hour)},
			}
			r := newNodePoolReconciler(newFakeProxmox())
			r.Now = func() time.Time { return now }
			p := &pass{VMNodePoolReconciler: r, nodePool: np}
			if tc.change != nil {
				tc.change(p)
			}
			got := p.otherVersions(ctx)
			says := func(vm string) string {
				if other, ok := got[vm]; !ok {
					return "?"
				} else if other {
					return "yes"
				}
				return "no"
			}
			if says("versions-old") != tc.old || says("versions-new") != tc.new {
				t.Errorf("old: %s, new: %s; want %s, %s", says("versions-old"), says("versions-new"), tc.old, tc.new)
			}
			left := time.Duration(0) // until the cluster's own version counts
			if tc.old == "?" && tc.since == 0 && (tc.versions == cluster || tc.versions == latest) {
				left = versionSettle
			}
			if p.recheck != left {
				t.Errorf("looks again in %v, want %v", p.recheck, left)
			}
			if got["versions-none"] {
				t.Error("a VM without a node is outdated")
			}
			if v := np.Status.NodeVersions; (v == nil) != (tc.since < 0) || v != nil && !v.Since.Time.Equal(now.Add(-tc.since)) {
				t.Errorf("status.nodeVersions = %+v, want it since %v", v, tc.since)
			}
		})
	}
}

// Nodes are moved to another version one at a time. When new nodes don't get it, that ends too.
func TestReplaceOutdatedVersions(t *testing.T) {
	for name, gets := range map[string]string{"versions-follow": "1.36.1", "versions-never": "1.36.0"} {
		t.Run(name, func(t *testing.T) {
			hc := versionedConfig(name, &v1alpha1.NodeVersions{Kubernetes: "1.36.0"})
			create(t, hc)
			s := startReplacing(t, name, 2, nil)
			s.passes(3)
			if s.left() != 2 || getNodePool(t, name).Status.OutdatedVMs != 0 {
				t.Fatalf("%d VMs left, %d outdated; want 2 and 0", s.left(), getNodePool(t, name).Status.OutdatedVMs)
			}
			hc.Spec.KubeadmJoin.Versions.Kubernetes = "1.36.1"
			update(t, hc)
			s.kubelet = gets
			s.pass()
			if n := getNodePool(t, name).Status.OutdatedVMs; n != 2 {
				t.Fatalf("%d VMs are outdated, want 2", n)
			}
			s.until("replaced", s.finished)
			var names []string
			for _, e := range getNodePool(t, name).Status.VMs {
				names = append(names, e.Name)
			}
			s.first = names
			s.passes(30)
			if s.left() != 2 || !s.finishedOnce() || s.most != 3 || s.fewest < 2 {
				t.Errorf("%d of the new VMs left, at most %d, at least %d usable; want 2, 3 and 2: %s", s.left(), s.most, s.fewest, s.says())
			}
		})
	}
}

func (s *replacing) finishedOnce() bool {
	np := getNodePool(s.t, s.name)
	return len(np.Status.VMs) == s.n && np.Status.ExtraVMs == 0 && np.Status.OutdatedVMs == 0
}

func TestPoolCaresForVersions(t *testing.T) {
	was := versionedConfig("cares", &v1alpha1.NodeVersions{Kubernetes: "1.36.0"})
	is := was.DeepCopy()
	if poolCares.Update(event.UpdateEvent{ObjectOld: was, ObjectNew: is}) {
		t.Error("a pass without any change")
	}
	is.Spec.KubeadmJoin.Versions.Kubernetes = "1.36.1"
	if !poolCares.Update(event.UpdateEvent{ObjectOld: was, ObjectNew: is}) {
		t.Error("no pass for another version")
	}
}

// Listing the nodes is allowed with the chart's defaults, without scaling for pending pods.
func TestVersionsWithChartPermissions(t *testing.T) {
	const name = "versions-rights"
	create(t, versionedConfig(name, &v1alpha1.NodeVersions{Kubernetes: "1.36.1"}))
	s := startReplacing(t, name, 1, func(spec *v1alpha1.VMNodePoolSpec) { spec.Disruption.Outdated = v1alpha1.OutdatedKeep })
	c := operatorClient(t, name)
	s.r.Client, s.r.Reader = c, c
	np := getNodePool(t, name)
	np.Status.VMs[0].Outdated, np.Status.OutdatedVMs = nil, 0
	np.Status.NodeVersions = &v1alpha1.PoolNodeVersions{Kubernetes: "1.36.1", Since: metav1.NewTime(s.now.Add(time.Second))}
	if err := k8sClient.Status().Update(context.Background(), &np); err != nil {
		t.Fatal(err)
	}
	s.kubelet = "1.36.0"
	s.pass()
	if np := getNodePool(t, name); np.Status.OutdatedVMs != 1 {
		t.Errorf("status = %+v, want its VM outdated", np.Status)
	}
}
