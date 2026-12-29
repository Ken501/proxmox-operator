package controller

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Ken501/proxmox-operator/api/v1alpha1"
	"github.com/Ken501/proxmox-operator/internal/ansible"
)

// nodePoolLabel is on the Kubernetes nodes of a VMNodePool's VMs. The chart keeps the
// operator off nodes that have it.
const nodePoolLabel = "pvekit.dev/vmnodepool"

// tokenMargin is how much longer than its run a bootstrap token stays valid.
const tokenMargin = 5 * time.Minute

// join creates the run's bootstrap token and returns how its hosts join the cluster.
func (r *HostConfigReconciler) join(ctx context.Context, hc *v1alpha1.HostConfig, in *inputs, timeout time.Duration) (*ansible.Join, error) {
	spec := hc.Spec.KubeadmJoin
	endpoint, hashes, err := r.clusterInfo(ctx)
	if err != nil {
		return nil, err
	}
	if spec.APIServerEndpoint != "" {
		endpoint = spec.APIServerEndpoint
	}
	server, err := r.ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("reading the API server's version: %w", err)
	}
	v, err := version.ParseGeneric(server)
	if err != nil {
		return nil, fmt.Errorf("the API server's version: %w", err)
	}

	kubernetes, containerd, err := nodeVersions(hc, v)
	if err != nil {
		return nil, problemf(v1alpha1.ReasonJoinNotPossible, "%v", err)
	}

	labels := map[string]string{}
	var taints []corev1.Taint
	if in.pool != nil && in.pool.Spec.Kubernetes != nil {
		maps.Copy(labels, in.pool.Spec.Kubernetes.Labels)
		taints = in.pool.Spec.Kubernetes.Taints
	}
	maps.Copy(labels, spec.Labels)
	if err := checkRegistration(labels, taints); err != nil {
		return nil, problemf(v1alpha1.ReasonJoinNotPossible, "%v", err)
	}

	id, secret := hc.Status.CurrentRun.BootstrapTokenID, randomString(16)
	token := &corev1.Secret{
		ObjectMeta: r.runMeta(hc, metav1.NamespaceSystem, tokenSecretName(id)),
		Type:       corev1.SecretTypeBootstrapToken,
		StringData: map[string]string{
			"token-id":                       id,
			"token-secret":                   secret,
			"description":                    "proxmox-operator: HostConfig " + hc.Name,
			"expiration":                     r.now().Add(timeout + tokenMargin).UTC().Format(time.RFC3339),
			"usage-bootstrap-authentication": "true",
			"usage-bootstrap-signing":        "true",
			"auth-extra-groups":              "system:bootstrappers:kubeadm:default-node-token",
		},
	}
	if err := r.replace(ctx, token); err != nil {
		return nil, err
	}

	j := &ansible.Join{
		APIServerEndpoint:     endpoint,
		Token:                 id + "." + secret,
		CACertHashes:          hashes,
		KubernetesVersion:     kubernetes,
		ContainerdVersion:     containerd,
		InstallPackages:       spec.InstallPackages == nil || *spec.InstallPackages,
		IgnorePreflightErrors: spec.IgnorePreflightErrors,
	}
	j.PackagesURL, j.PackagesKey = packages(spec.KubernetesPackages, r.KubernetesPackages, v)
	if len(taints) > 0 {
		j.Taints = taints
	}
	j.Labels = formatLabels(labels)
	return j, nil
}

// defaultPackages is the Kubernetes project's own repository.
const defaultPackages = "https://pkgs.k8s.io/core:/stable:/{minor}/deb"

// packages returns the repository that hosts install Kubernetes from, and its key: that of the
// HostConfig, else that of the operator. They aren't mixed, as a key belongs to its repository.
func packages(own, fallback *v1alpha1.KubernetesPackages, server *version.Version) (repo, key string) {
	repo = defaultPackages
	if own == nil {
		own = fallback
	}
	if own != nil {
		repo, key = strings.TrimRight(own.URL, "/"), own.Key
	}
	if key != "" {
		key = strings.TrimSpace(key) + "\n"
	}
	return strings.ReplaceAll(repo, "{minor}", fmt.Sprintf("v%d.%d", server.Major(), server.Minor())), key
}

var (
	packagesURL = regexp.MustCompile(`^https?://[a-zA-Z0-9.-]+(:[0-9]{1,5})?(/([a-zA-Z0-9._~:%+=-]|\{minor\})*)*$`)
	packagesKey = regexp.MustCompile(`^\s*-----BEGIN PGP PUBLIC KEY BLOCK-----`)
)

// ParsePackages reads the operator's own setting, which has the same rules as a HostConfig's.
func ParsePackages(s string) (*v1alpha1.KubernetesPackages, error) {
	var p v1alpha1.KubernetesPackages
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	switch {
	case p == v1alpha1.KubernetesPackages{}:
		return nil, nil
	case p.URL == "":
		return nil, errors.New("the key needs a url")
	case !packagesURL.MatchString(p.URL):
		return nil, fmt.Errorf("%q isn't the http(s) URL of a repository", p.URL)
	case p.Key != "" && !packagesKey.MatchString(p.Key):
		return nil, errors.New("the key isn't an ASCII-armored PGP public key")
	case p.Key == "" && !strings.HasPrefix(p.URL, "https://"):
		return nil, errors.New("a url without https needs the key")
	}
	return &p, nil
}

// nodeVersions returns the versions to install, empty for the default. kubeadm only joins a
// cluster of its own minor version.
func nodeVersions(hc *v1alpha1.HostConfig, server *version.Version) (kubernetes, containerd string, err error) {
	want := hc.Spec.KubeadmJoin.Versions
	if want == nil {
		return "", "", nil
	}
	kubernetes = want.Kubernetes
	switch kubernetes {
	case "":
	case v1alpha1.SameAsCluster:
		kubernetes = fmt.Sprintf("%d.%d.%d", server.Major(), server.Minor(), server.Patch())
	case v1alpha1.LatestPatch:
		st := hc.Status.KubernetesVersions
		if st == nil || st.Version == "" || !sameMinor(st.Version, server) {
			why := "it is looked for soon"
			if st != nil && st.Message != "" {
				why = st.Message
			}
			return "", "", fmt.Errorf("the newest patch version of Kubernetes %d.%d isn't known yet: %s", server.Major(), server.Minor(), why)
		}
		kubernetes = st.Version
	default:
		v, err := version.ParseGeneric(kubernetes)
		if err != nil {
			return "", "", fmt.Errorf("versions.kubernetes: %w", err)
		}
		if v.Major() != server.Major() || v.Minor() != server.Minor() {
			return "", "", fmt.Errorf("versions.kubernetes is %s, but the cluster has %d.%d: only a version %d.%d.x can join it", kubernetes, server.Major(), server.Minor(), server.Major(), server.Minor())
		}
	}
	return kubernetes, want.Containerd, nil
}

// checkRegistration checks the labels and taints a node registers with, as the API server
// would. Someone who may only write VMNodePools sets them, and Ansible would evaluate
// templates in them.
func checkRegistration(labels map[string]string, taints []corev1.Taint) error {
	check := func(kind, key, value string) error {
		if errs := append(validation.IsQualifiedName(key), validation.IsValidLabelValue(value)...); len(errs) > 0 {
			return fmt.Errorf("the %s %q with the value %q isn't valid: %s", kind, key, value, errs[0])
		}
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(labels)) {
		if err := check("label", key, labels[key]); err != nil {
			return err
		}
	}
	for _, t := range taints {
		if err := check("taint", t.Key, t.Value); err != nil {
			return err
		}
		switch t.Effect {
		case corev1.TaintEffectNoSchedule, corev1.TaintEffectPreferNoSchedule, corev1.TaintEffectNoExecute:
		default:
			return fmt.Errorf("the taint %q has the effect %q; it must be NoSchedule, PreferNoSchedule or NoExecute", t.Key, t.Effect)
		}
	}
	return nil
}

// clusterInfo reads the API server's host:port and the hashes that pin the cluster's
// CA from the ConfigMap kubeadm publishes for joining nodes.
func (r *HostConfigReconciler) clusterInfo(ctx context.Context) (string, []string, error) {
	var cm corev1.ConfigMap
	err := r.Reader.Get(ctx, types.NamespacedName{Namespace: metav1.NamespacePublic, Name: "cluster-info"}, &cm)
	if client.IgnoreNotFound(err) != nil {
		return "", nil, err
	}
	if err != nil {
		return "", nil, problemf(v1alpha1.ReasonJoinNotPossible, "the ConfigMap kube-public/cluster-info doesn't exist: this isn't a kubeadm cluster")
	}
	endpoint, hashes, err := parseClusterInfo(cm.Data["kubeconfig"])
	if err != nil {
		return "", nil, problemf(v1alpha1.ReasonJoinNotPossible, "the ConfigMap kube-public/cluster-info: %v", err)
	}
	return endpoint, hashes, nil
}

func parseClusterInfo(kubeconfig string) (string, []string, error) {
	cfg, err := clientcmd.Load([]byte(kubeconfig))
	if err != nil {
		return "", nil, err
	}
	// kubeadm writes one cluster, without a name.
	for _, c := range cfg.Clusters {
		u, err := url.Parse(c.Server)
		if err != nil {
			return "", nil, err
		}
		hashes, err := caHashes(c.CertificateAuthorityData)
		return u.Host, hashes, err
	}
	return "", nil, errors.New("its kubeconfig has no cluster")
}

// caHashes returns kubeadm's pins of the certificates: sha256 of the public key info.
func caHashes(data []byte) ([]string, error) {
	var hashes []string
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
		hashes = append(hashes, "sha256:"+hex.EncodeToString(sum[:]))
	}
	if len(hashes) == 0 {
		return nil, errors.New("its kubeconfig has no CA certificate")
	}
	return hashes, nil
}

func tokenSecretName(id string) string { return "bootstrap-token-" + id }

// randomString returns n random characters of a bootstrap token's alphabet.
func randomString(n int) string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		x, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			panic(err)
		}
		b[i] = chars[x.Int64()]
	}
	return string(b)
}

func ptrTo[T any](v T) *T { return &v }
