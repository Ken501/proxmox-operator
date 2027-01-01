package controller

import (
	"context"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
)

// Which nodes have other versions of Kubernetes and containerd than a new one would get.

// versionSettle is how long the cluster's own version must stay the same before nodes are
// outdated by it. While a control plane is upgraded, its API servers have different versions.
const versionSettle = 10 * time.Minute

// otherVersions says of each VM whether its Kubernetes node has other versions than the
// HostConfig sets. VMs it can't tell of are missing.
func (p *pass) otherVersions(ctx context.Context) map[string]bool {
	st := &p.nodePool.Status
	other := map[string]bool{}
	log := ctrl.LoggerFrom(ctx)
	var configs v1alpha1.HostConfigList
	if err := p.List(ctx, &configs); err != nil {
		log.Info("couldn't compare the versions of the nodes; trying again", "error", err.Error())
		return nil
	}
	hc := joinOf(p.nodePool, configs.Items)
	if hc == nil || versionsOf(hc) == nil {
		st.NodeVersions = nil
		for _, e := range st.VMs {
			other[e.Name] = false
		}
		return other
	}
	kubernetes, containerd, err := p.wantedVersions(hc)
	if err != nil {
		log.Info("couldn't tell which versions new nodes get; trying again", "error", err.Error())
		return nil
	}
	if now := st.NodeVersions; now == nil || now.Kubernetes != kubernetes || now.Containerd != containerd {
		st.NodeVersions = &v1alpha1.PoolNodeVersions{Kubernetes: kubernetes, Containerd: containerd, Since: metav1.NewTime(p.now().Truncate(time.Second))}
	}
	since := st.NodeVersions.Since.Time
	settled, certain := true, since // from then on, new VMs get these versions
	if k := versionsOf(hc).Kubernetes; k == v1alpha1.SameAsCluster || k == v1alpha1.LatestPatch {
		certain = since.Add(versionSettle)
		if left := certain.Sub(p.now()); left > 0 {
			settled = false
			p.recheckIn(left)
		}
	}

	var nodes corev1.NodeList
	if err := p.Reader.List(ctx, &nodes, client.MatchingLabels{nodePoolLabel: p.nodePool.Name}); err != nil {
		log.Info("couldn't read the versions of the nodes; trying again", "error", err.Error())
		return nil
	}
	has := map[string]corev1.NodeSystemInfo{}
	for i := range nodes.Items {
		has[nodes.Items[i].Name] = nodes.Items[i].Status.NodeInfo
	}
	for _, e := range st.VMs {
		info, ok := has[e.Name]
		if !ok || info.KubeletVersion == "" {
			continue
		}
		kubelet := plainVersion(info.KubeletVersion)
		if agentOf(hc) != nil {
			kubelet = strings.TrimPrefix(info.KubeletVersion, "v") // +k3s2 is another release
		}
		differs := kubernetes != "" && kubelet != kubernetes ||
			containerd != "" && plainVersion(info.ContainerRuntimeVersion) != containerd
		// A newer VM that has other versions all the same would get them again: replacing it
		// would never end. One from while the cluster's own version changed may have got the old one.
		if differs && !createdAt(e, p.now()).Before(certain) {
			differs = false
		}
		if differs && !settled {
			continue // as it was
		}
		other[e.Name] = differs
	}
	return other
}

func (p *pass) wantedVersions(hc *v1alpha1.HostConfig) (kubernetes, containerd string, err error) {
	server, err := p.ServerVersion()
	if err != nil {
		return "", "", err
	}
	if a := agentOf(hc); a != nil {
		kubernetes, err = a.choose(server)
		return kubernetes, "", err
	}
	v, err := version.ParseGeneric(server)
	if err != nil {
		return "", "", err
	}
	return nodeVersions(hc, v)
}

// versionsOf are the versions that a HostConfig sets, or nil. k3s and RKE2 have containerd built in.
func versionsOf(hc *v1alpha1.HostConfig) *v1alpha1.NodeVersions {
	if hc.Spec.KubeadmJoin != nil {
		return hc.Spec.KubeadmJoin.Versions
	}
	if a := agentOf(hc); a != nil && a.version != "" {
		return &v1alpha1.NodeVersions{Kubernetes: a.version}
	}
	return nil
}

// plainVersion returns 1.36.4 for v1.36.4 and 2.2.1 for containerd://2.2.1-0ubuntu1.
func plainVersion(s string) string {
	if _, v, ok := strings.Cut(s, "://"); ok {
		s = v
	}
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexAny(s, "-+~"); i >= 0 {
		s = s[:i]
	}
	return s
}
