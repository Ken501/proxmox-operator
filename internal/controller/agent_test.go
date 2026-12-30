package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/ansible"
)

const k3sServer = "https://k3s.example.com:6443"

func TestHostConfigJoinsK3s(t *testing.T) {
	ctx := context.Background()
	const ca = "-----BEGIN CERTIFICATE-----\nk3s\n-----END CERTIFICATE-----\n"
	create(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "kube-root-ca.crt"}, Data: map[string]string{"ca.crt": ca}})
	pool := &v1alpha1.VMNodePool{ObjectMeta: metav1.ObjectMeta{Name: "agents"}, Spec: validVMNodePool("agents", "any").Spec}
	pool.Spec.Kubernetes = &v1alpha1.KubernetesNode{
		Labels: map[string]string{"tier": "batch"},
		Taints: []corev1.Taint{{Key: "batch", Effect: corev1.TaintEffectNoSchedule}, {Key: "a", Value: "b", Effect: corev1.TaintEffectNoExecute}},
	}
	create(t, pool)
	pool.Status.VMs = []v1alpha1.VMStatus{{Name: "agents-aaaaa", VMID: 100, Node: "pve1", Phase: v1alpha1.VMPhaseReady, Addresses: []string{"192.0.2.10"}, HostKeys: []string{testHostKey(100)}}}
	if err := k8sClient.Status().Update(ctx, pool); err != nil {
		t.Fatal(err)
	}
	hc := newHostConfig("k3s", func(s *v1alpha1.HostConfigSpec) {
		s.Hosts, s.Playbooks = nil, nil
		s.VMNodePoolRef = &v1alpha1.VMNodePoolReference{Name: "agents"}
		s.K3sJoin = &v1alpha1.K3sJoin{ServerURL: k3sServer, Labels: map[string]string{"own": "yes"}, Images: &v1alpha1.ImageSources{Pause: "example.com/pause:1"}}
	})
	create(t, hc)
	createSSHSecret(t, hc)
	r := hostConfigReconciler()
	r.Proxy = &v1alpha1.Proxy{URL: "http://proxy.example.com:3128"}

	// Not a k3s cluster
	got := runHostConfig(t, r, "k3s")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonJoinNotPossible || !strings.Contains(c.Message, "isn't a cluster of k3s") {
		t.Fatalf("condition = %+v", c)
	}
	r.ServerVersion = func() (string, error) { return "v1.36.8+k3s1", nil }
	got = runHostConfig(t, r, "k3s")
	run := got.Status.CurrentRun
	if run == nil {
		t.Fatalf("no run: %+v", got.Status)
	}
	var token, files corev1.Secret
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: "kube-system", Name: "bootstrap-token-" + run.BootstrapTokenID}, &token); err != nil {
		t.Fatal(err)
	}
	if g := string(token.Data["auth-extra-groups"]); g != "system:bootstrappers:k3s:default-node-token" {
		t.Errorf("groups = %s", g)
	}
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: testNamespace, Name: run.JobName}, &files); err != nil {
		t.Fatal(err)
	}
	var join struct {
		Version string         `json:"pvekit_agent_version"`
		URL     string         `json:"pvekit_agent_url"`
		Config  map[string]any `json:"pvekit_agent_config"`
		Labels  string         `json:"pvekit_node_labels"`
		Proxy   string         `json:"pvekit_proxy"`
		NoProxy string         `json:"pvekit_no_proxy"`
	}
	if err := json.Unmarshal(files.Data["join.json"], &join); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(ca))
	if want := "K10" + hex.EncodeToString(sum[:]) + "::" + run.BootstrapTokenID + "." + string(token.Data["token-secret"]); join.Config["token"] != want || join.Config["server"] != k3sServer {
		t.Errorf("config = %v, want the token %s", join.Config, want)
	}
	if b, _ := json.Marshal(join.Config["node-taint"]); string(b) != `["batch=:NoSchedule","a=b:NoExecute"]` {
		t.Errorf("taints = %s", b)
	}
	if join.Version != "1.36.8+k3s1" || join.URL != k3sDownloads+"/v1.36.8%2Bk3s1" || join.Labels != "own=yes,tier=batch" || join.Config["pause-image"] != "example.com/pause:1" {
		t.Errorf("join = %+v", join)
	}
	if join.Proxy != "http://proxy.example.com:3128" || !strings.Contains(join.NoProxy, "k3s.example.com") {
		t.Errorf("proxy = %s, not for %s", join.Proxy, join.NoProxy)
	}
	if !strings.Contains(string(files.Data["site.yaml"]), "agent.yaml") || files.Data["join.yaml"] != nil {
		t.Errorf("site = %s", files.Data["site.yaml"])
	}

	// Configured, but only Ready with its node
	finishJob(t, run.JobName, "agents-aaaaa ok\n", true)
	got = runHostConfig(t, r, "k3s")
	if c := condition(t, got.Status.Conditions, "Ready"); c.Reason != v1alpha1.ReasonNodesNotReady {
		t.Errorf("condition = %+v", c)
	}
	if !joins(got) || joinOf(pool, []v1alpha1.HostConfig{*got}) == nil {
		t.Error("the pool isn't scaled for pending pods")
	}
}

func TestAgentVersion(t *testing.T) {
	for _, c := range []struct {
		kind              ansible.Agent
		want, server, got string
	}{
		{ansible.K3s, "", "v1.36.8+k3s1", "1.36.8+k3s1"},
		{ansible.K3s, "Cluster", "v1.36.8+k3s1", "1.36.8+k3s1"},
		{ansible.K3s, "1.36.9+k3s2", "v1.36.8+k3s1", "1.36.9+k3s2"},
		{ansible.K3s, "1.37.0+k3s1", "v1.36.8+k3s1", ""},
		{ansible.K3s, "", "v1.36.8", ""},
		{ansible.K3s, "", "v1.36.8+rke2r1", ""},
		{ansible.RKE2, "", "v1.36.8+rke2r1", "1.36.8+rke2r1"},
		{ansible.RKE2, "1.36.7+rke2r2", "v1.36.8+rke2r1", "1.36.7+rke2r2"},
		{ansible.RKE2, "", "v1.36.8+k3s1", ""},
	} {
		got, err := (&agent{kind: c.kind, version: c.want}).choose(c.server)
		if got != c.got || (err == nil) != (c.got != "") {
			t.Errorf("%s %q for %q = %q, %v; want %q", c.kind, c.want, c.server, got, err, c.got)
		}
	}
}

func TestAgentOfRKE2(t *testing.T) {
	proxy, images := &v1alpha1.Proxy{URL: "http://p.example.com"}, &v1alpha1.ImageSources{Pause: "example.com/pause:1"}
	hc := newHostConfig("rke2", func(s *v1alpha1.HostConfigSpec) {
		s.RKE2Join = &v1alpha1.RKE2Join{ServerURL: "https://rke2.example.com:9345", Version: "1.36.8+rke2r1", Proxy: proxy, Images: images, Labels: map[string]string{"a": "b"}}
	})
	a := agentOf(hc)
	if a == nil || a.kind != ansible.RKE2 || a.url != "https://rke2.example.com:9345" || a.downloads != rke2Downloads || a.proxy != proxy || a.images != images {
		t.Fatalf("agent = %+v", a)
	}
	if !joinsCluster(hc) || joinLabels(hc)["a"] != "b" || versionsOf(hc).Kubernetes != "1.36.8+rke2r1" {
		t.Error("labels or version are missing")
	}
	hc.Spec.RKE2Join.DownloadURL = "https://mirror.example.com/rke2"
	if a := agentOf(hc); a.downloads != "https://mirror.example.com/rke2" {
		t.Errorf("downloads = %s", a.downloads)
	}
}

// Another release of k3s with the same Kubernetes version makes a node outdated.
func TestOtherVersionsK3s(t *testing.T) {
	const name = "k3s-versions"
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "k3s-versions-a", Labels: map[string]string{nodePoolLabel: name}}}
	create(t, node)
	node.Status.NodeInfo = corev1.NodeSystemInfo{KubeletVersion: "v1.36.8+k3s1", ContainerRuntimeVersion: "containerd://2.3.8-k3s1.36"}
	if err := k8sClient.Status().Update(context.Background(), node); err != nil {
		t.Fatal(err)
	}
	hc := newHostConfig(name, func(s *v1alpha1.HostConfigSpec) {
		s.Hosts, s.Playbooks = nil, nil
		s.VMNodePoolRef = &v1alpha1.VMNodePoolReference{Name: name}
		s.K3sJoin = &v1alpha1.K3sJoin{ServerURL: k3sServer}
	})
	create(t, hc)
	for _, c := range []struct {
		version string
		want    bool
	}{{"", false}, {"1.36.8+k3s1", false}, {"1.36.8+k3s2", true}} {
		hc = getHostConfig(t, name)
		hc.Spec.K3sJoin.Version = c.version
		if err := k8sClient.Update(context.Background(), hc); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		p := &pass{VMNodePoolReconciler: &VMNodePoolReconciler{Client: k8sClient, Reader: k8sClient, Now: func() time.Time { return now },
			ServerVersion: func() (string, error) { return "v1.36.8+k3s1", nil }}, nodePool: &v1alpha1.VMNodePool{ObjectMeta: metav1.ObjectMeta{Name: name}}}
		p.nodePool.Status.VMs = []v1alpha1.VMStatus{{Name: "k3s-versions-a", CreatedAt: &metav1.Time{Time: now.Add(-time.Hour)}}}
		if got, ok := p.otherVersions(context.Background())["k3s-versions-a"]; !ok || got != c.want {
			t.Errorf("version %q: outdated = %v (%v), want %v", c.version, got, ok, c.want)
		}
	}
}

func TestK3sJoinValidation(t *testing.T) {
	for _, c := range []struct {
		name string
		join v1alpha1.K3sJoin
		rke2 *v1alpha1.RKE2Join
		both bool
		ok   bool
	}{
		{name: "good", join: v1alpha1.K3sJoin{ServerURL: k3sServer, Version: "1.36.8+k3s1", DownloadURL: "https://mirror.example.com/k3s"}, ok: true},
		{name: "the cluster's", join: v1alpha1.K3sJoin{ServerURL: "https://192.0.2.1:6443", Version: "Cluster"}, ok: true},
		{name: "no server"},
		{name: "http", join: v1alpha1.K3sJoin{ServerURL: "http://k3s.example.com:6443"}},
		{name: "a path", join: v1alpha1.K3sJoin{ServerURL: k3sServer + "/x"}},
		{name: "kubeadm's version", join: v1alpha1.K3sJoin{ServerURL: k3sServer, Version: "1.36.8"}},
		{name: "a download without https", join: v1alpha1.K3sJoin{ServerURL: k3sServer, DownloadURL: "http://mirror.example.com"}},
		{name: "k3s' version for RKE2", rke2: &v1alpha1.RKE2Join{ServerURL: "https://rke2.example.com:9345", Version: "1.36.8+k3s1"}},
		{name: "RKE2", rke2: &v1alpha1.RKE2Join{ServerURL: "https://rke2.example.com:9345", Version: "1.36.8+rke2r1"}, ok: true},
		{name: "k3s and RKE2", join: v1alpha1.K3sJoin{ServerURL: k3sServer}, rke2: &v1alpha1.RKE2Join{ServerURL: "https://rke2.example.com:9345"}},
		{name: "both", join: v1alpha1.K3sJoin{ServerURL: k3sServer}, both: true},
	} {
		hc := newHostConfig("k3s-valid", func(s *v1alpha1.HostConfigSpec) {
			s.Playbooks, s.RKE2Join = nil, c.rke2
			if c.rke2 == nil || c.join.ServerURL != "" {
				s.K3sJoin = &c.join
			}
			if c.both {
				s.KubeadmJoin = &v1alpha1.KubeadmJoin{}
			}
		})
		err := k8sClient.Create(context.Background(), hc)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
		if err == nil {
			if derr := k8sClient.Delete(context.Background(), hc); derr != nil {
				t.Fatal(derr)
			}
		}
	}
}
