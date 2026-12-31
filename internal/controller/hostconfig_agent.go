package controller

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/version"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/ansible"
)

// agent is how hosts join a cluster of k3s or RKE2, which contains k3s and works the same way.
type agent struct {
	kind                    ansible.Agent
	version, url, downloads string
	proxy                   *v1alpha1.Proxy
	images                  *v1alpha1.ImageSources
	labels                  map[string]string
}

// The releases of the projects.
const (
	k3sDownloads  = "https://github.com/k3s-io/k3s/releases/download"
	rke2Downloads = "https://github.com/rancher/rke2/releases/download"
)

// agentOf returns how a HostConfig joins its hosts to k3s or RKE2, or nil.
func agentOf(hc *v1alpha1.HostConfig) *agent {
	var a *agent
	if j := hc.Spec.K3sJoin; j != nil {
		a = &agent{ansible.K3s, j.Version, j.ServerURL, cmp.Or(j.DownloadURL, k3sDownloads), j.Proxy, j.Images, j.Labels}
	}
	if j := hc.Spec.RKE2Join; j != nil {
		a = &agent{ansible.RKE2, j.Version, j.ServerURL, cmp.Or(j.DownloadURL, rke2Downloads), j.Proxy, j.Images, j.Labels}
	}
	return a
}

// joinAgent creates the run's bootstrap token and returns how its hosts join the cluster.
func (r *HostConfigReconciler) joinAgent(ctx context.Context, hc *v1alpha1.HostConfig, a *agent, in *inputs, run v1alpha1.HostConfigRun, timeout time.Duration) (*ansible.Join, error) {
	server, err := r.ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("reading the API server's version: %w", err)
	}
	v, err := a.choose(server)
	if err != nil {
		return nil, problemf(v1alpha1.ReasonJoinNotPossible, "%v", err)
	}
	labels, taints, err := registration(hc, in)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(a.url)
	if err != nil {
		return nil, problemf(v1alpha1.ReasonJoinNotPossible, "serverURL isn't a valid URL")
	}
	// Kubernetes publishes the cluster's CA in every namespace. With its hash in the token, hosts
	// refuse any other server.
	ca, err := r.configMapKey(ctx, "kube-root-ca.crt", "ca.crt")
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(ca))
	// RKE2 takes the group of k3s too.
	token, err := r.bootstrapToken(ctx, hc, run, timeout, "system:bootstrappers:k3s:default-node-token")
	if err != nil {
		return nil, err
	}
	k := &ansible.AgentJoin{
		Agent:       a.kind,
		ServerURL:   a.url,
		Token:       "K10" + hex.EncodeToString(sum[:]) + "::" + token,
		Version:     v,
		DownloadURL: strings.TrimRight(a.downloads, "/"),
	}
	for _, t := range taints {
		k.Taints = append(k.Taints, formatTaint(t))
	}
	j := &ansible.Join{Agent: k, Labels: formatLabels(labels)}
	r.sources(j, hc, in, a.images, net.JoinHostPort(u.Hostname(), u.Port()))
	return j, nil
}

func formatTaint(t corev1.Taint) string {
	return t.Key + "=" + t.Value + ":" + string(t.Effect)
}

// choose returns the version to install, such as 1.36.8+k3s1.
func (a *agent) choose(server string) (string, error) {
	own := strings.TrimPrefix(server, "v")
	s, err := version.ParseGeneric(server)
	if err != nil {
		return "", fmt.Errorf("the API server's version: %w", err)
	}
	if !strings.Contains(own, "+"+string(a.kind)) {
		return "", fmt.Errorf("this isn't a cluster of %s: its version is %s", a.kind, server)
	}
	if a.version == "" || a.version == v1alpha1.SameAsCluster {
		return own, nil
	}
	if !sameMinor(a.version, s) {
		return "", fmt.Errorf("version is %s, but the cluster has %d.%d: only a version %d.%d.x can join it", a.version, s.Major(), s.Minor(), s.Major(), s.Minor())
	}
	return a.version, nil
}
