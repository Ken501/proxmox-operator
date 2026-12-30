package controller

import (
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

// k3sDownloads has the releases of the k3s project.
const k3sDownloads = "https://github.com/k3s-io/k3s/releases/download"

// joinK3s creates the run's bootstrap token and returns how its hosts join the k3s cluster.
func (r *HostConfigReconciler) joinK3s(ctx context.Context, hc *v1alpha1.HostConfig, in *inputs, timeout time.Duration) (*ansible.Join, error) {
	spec := hc.Spec.K3sJoin
	server, err := r.ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("reading the API server's version: %w", err)
	}
	v, err := k3sVersion(spec, server)
	if err != nil {
		return nil, problemf(v1alpha1.ReasonJoinNotPossible, "%v", err)
	}
	labels, taints, err := registration(hc, in)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(spec.ServerURL)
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
	token, err := r.bootstrapToken(ctx, hc, timeout, "system:bootstrappers:k3s:default-node-token")
	if err != nil {
		return nil, err
	}
	k := &ansible.K3s{
		ServerURL:   spec.ServerURL,
		Token:       "K10" + hex.EncodeToString(sum[:]) + "::" + token,
		Version:     v,
		DownloadURL: k3sDownloads,
	}
	if spec.DownloadURL != "" {
		k.DownloadURL = strings.TrimRight(spec.DownloadURL, "/")
	}
	for _, t := range taints {
		k.Taints = append(k.Taints, formatTaint(t))
	}
	j := &ansible.Join{K3s: k, Labels: formatLabels(labels)}
	r.sources(j, hc, in, spec.Images, net.JoinHostPort(u.Hostname(), u.Port()))
	return j, nil
}

func formatTaint(t corev1.Taint) string {
	return t.Key + "=" + t.Value + ":" + string(t.Effect)
}

// k3sVersion returns the version of k3s to install, such as 1.36.8+k3s1.
func k3sVersion(spec *v1alpha1.K3sJoin, server string) (string, error) {
	own := strings.TrimPrefix(server, "v")
	s, err := version.ParseGeneric(server)
	if err != nil {
		return "", fmt.Errorf("the API server's version: %w", err)
	}
	if !strings.Contains(own, "+k3s") {
		return "", fmt.Errorf("this isn't a k3s cluster: its version is %s", server)
	}
	if spec.Version == "" || spec.Version == v1alpha1.SameAsCluster {
		return own, nil
	}
	if !sameMinor(spec.Version, s) {
		return "", fmt.Errorf("version is %s, but the cluster has %d.%d: only a version %d.%d.x can join it", spec.Version, s.Major(), s.Minor(), s.Major(), s.Minor())
	}
	return spec.Version, nil
}
