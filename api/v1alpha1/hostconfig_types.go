package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// HostConfigSpec describes how remote hosts are configured: which hosts, how to log in
// to them over SSH, and what Ansible runs on them.
// +kubebuilder:validation:XValidation:rule="has(self.hosts) != has(self.vmNodePoolRef)",message="set exactly one of hosts or vmNodePoolRef"
// +kubebuilder:validation:XValidation:rule="has(self.files) || has(self.playbooks) || has(self.kubeadmJoin) || has(self.k3sJoin) || has(self.rke2Join)",message="set at least one of files, playbooks, kubeadmJoin, k3sJoin and rke2Join"
// +kubebuilder:validation:XValidation:rule="[has(self.kubeadmJoin), has(self.k3sJoin), has(self.rke2Join)].filter(x, x).size() <= 1",message="set only one of kubeadmJoin, k3sJoin and rke2Join"
// +kubebuilder:validation:XValidation:rule="!has(self.rollout) || !has(self.rollout.drain) || !self.rollout.drain || has(self.kubeadmJoin) || has(self.k3sJoin) || has(self.rke2Join)",message="rollout.drain needs kubeadmJoin, k3sJoin or rke2Join"
type HostConfigSpec struct {
	// Hosts are the machines to configure. They can be any machines the cluster
	// reaches over SSH, not only VMs the operator created.
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=200
	// +optional
	Hosts []Host `json:"hosts,omitempty"`

	// VMNodePoolRef configures every VM of a VMNodePool, including VMs the pool adds
	// later, as soon as each one is Ready.
	// +optional
	VMNodePoolRef *VMNodePoolReference `json:"vmNodePoolRef,omitempty"`

	// SSH is how to log in to the hosts.
	SSH SSHSpec `json:"ssh"`

	// Files are copied to every host before the playbooks run, for example certificates.
	// +listType=map
	// +listMapKey=path
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=100
	// +optional
	Files []HostFile `json:"files,omitempty"`

	// Playbooks run in order on every host. The play's `hosts` should be `all`.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=20
	// +optional
	Playbooks []Playbook `json:"playbooks,omitempty"`

	// Variables are passed to the playbooks as extra variables. They are stored in
	// plain text: use VariablesSecretRef for secrets.
	// +optional
	Variables map[string]string `json:"variables,omitempty"`

	// VariablesSecretRef selects a Secret key that holds a YAML or JSON document of
	// extra variables. They take precedence over Variables.
	// +optional
	VariablesSecretRef *KeyReference `json:"variablesSecretRef,omitempty"`

	// KubeadmJoin, when set, joins every host to the cluster the operator runs in with
	// `kubeadm join`, after the playbooks. Each host becomes a worker node named after
	// the host.
	// +optional
	KubeadmJoin *KubeadmJoin `json:"kubeadmJoin,omitempty"`

	// K3sJoin, when set, joins every host to the k3s cluster the operator runs in, as an agent,
	// after the playbooks. Each host becomes a node named after the host.
	// +optional
	K3sJoin *K3sJoin `json:"k3sJoin,omitempty"`

	// RKE2Join, when set, joins every host to the RKE2 cluster the operator runs in, as an agent,
	// after the playbooks. Each host becomes a node named after the host.
	// +optional
	RKE2Join *RKE2Join `json:"rke2Join,omitempty"`

	// Rollout, when set, brings a change to a few hosts at a time instead of to all at once.
	// +optional
	Rollout *Rollout `json:"rollout,omitempty"`

	// Job has settings of the Jobs that configure the hosts.
	// +optional
	Job *JobSpec `json:"job,omitempty"`

	// Timeout bounds one run, including its retries.
	// +kubebuilder:default="30m"
	// +optional
	Timeout *metav1.Duration `json:"timeout,omitempty"`
}

// Rollout is how a change reaches hosts that are configured already. New hosts never wait.
type Rollout struct {
	// MaxUnavailable is how many hosts may be configured or not available at the same time: a
	// number, or a percentage of the HostConfig's hosts, rounded up. A host isn't available
	// while its VM isn't Ready and, with KubeadmJoin, while its node isn't Ready.
	// +kubebuilder:default="1"
	// +kubebuilder:validation:Pattern=`^([1-9][0-9]{0,4}|[1-9][0-9]?%|100%)$`
	// +optional
	MaxUnavailable string `json:"maxUnavailable,omitempty"`

	// Drain moves the pods off a host's node before a changed configuration goes to it, and lets
	// pods on the node again when it is Ready after the run. Needs kubeadmJoin, k3sJoin or rke2Join.
	// +optional
	Drain bool `json:"drain,omitempty"`
}

// JobSpec are settings of a HostConfig's Jobs.
type JobSpec struct {
	// Image replaces the Ansible image of the operator's Helm values (`hostConfigs.image`),
	// for example for more collections. The Helm value `hostConfigs.allowedImages` must allow
	// it. Another image doesn't configure hosts again.
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$`
	// +kubebuilder:validation:MaxLength=512
	// +optional
	Image string `json:"image,omitempty"`
}

// Host is a machine to configure.
type Host struct {
	// Name identifies the host. It is its Ansible inventory name and, with
	// KubeadmJoin, its Kubernetes node name.
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`

	// Address is the IP address or DNS name to connect to.
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9]([a-zA-Z0-9.:-]*[a-zA-Z0-9])?$`
	// +kubebuilder:validation:MaxLength=253
	Address string `json:"address"`

	// Port is the SSH port.
	// +kubebuilder:default=22
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`
}

// VMNodePoolReference names a VMNodePool.
type VMNodePoolReference struct {
	// Name of the VMNodePool.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// SSHSpec is how to log in to the hosts.
type SSHSpec struct {
	// User to log in as. Unless it is root, it needs passwordless sudo.
	// +kubebuilder:validation:Pattern=`^[a-z_][a-z0-9_-]*$`
	// +kubebuilder:validation:MaxLength=32
	User string `json:"user"`

	// PrivateKeySecretRef selects the private key, without a passphrase, in a Secret in
	// the operator's namespace. The key defaults to `ssh-privatekey`, the one a
	// `kubernetes.io/ssh-auth` Secret uses.
	PrivateKeySecretRef SSHKeyReference `json:"privateKeySecretRef"`

	// KnownHosts are the hosts' public keys, in the format of an OpenSSH known_hosts
	// file. When set, hosts whose key is missing or different are refused. When unset,
	// any host key is accepted, which doesn't protect against an impersonated host.
	// +optional
	KnownHosts string `json:"knownHosts,omitempty"`
}

// SSHKeyReference selects an SSH private key in a Secret.
type SSHKeyReference struct {
	// Name of the Secret, in the operator's namespace.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Key in the Secret.
	// +kubebuilder:default=ssh-privatekey
	// +optional
	Key string `json:"key,omitempty"`
}

// KeyReference selects a key of a Secret or ConfigMap in the operator's namespace.
type KeyReference struct {
	// Name of the object, in the operator's namespace.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Key in the object.
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`
}

// Playbook is an Ansible playbook.
// +kubebuilder:validation:XValidation:rule="has(self.inline) != has(self.configMapRef)",message="set exactly one of inline or configMapRef"
type Playbook struct {
	// Inline is the playbook's YAML.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Inline string `json:"inline,omitempty"`

	// ConfigMapRef selects a ConfigMap key that holds the playbook's YAML. A change to
	// it configures the hosts again, within the operator's resync period.
	// +optional
	ConfigMapRef *KeyReference `json:"configMapRef,omitempty"`
}

// HostFile is a file copied to the hosts from a Secret or a ConfigMap.
// +kubebuilder:validation:XValidation:rule="has(self.secretRef) != has(self.configMapRef)",message="set exactly one of secretRef or configMapRef"
type HostFile struct {
	// Path of the file on the hosts. Missing directories are created. A file that is
	// there is replaced.
	// +kubebuilder:validation:Pattern=`^(/[a-zA-Z0-9@_+:.-]+)+$`
	// +kubebuilder:validation:MaxLength=1024
	Path string `json:"path"`

	// SecretRef selects the Secret key that holds the content. A change to it configures
	// the hosts again, within the operator's resync period.
	// +optional
	SecretRef *KeyReference `json:"secretRef,omitempty"`

	// ConfigMapRef selects the ConfigMap key that holds the content, for files that
	// aren't secret.
	// +optional
	ConfigMapRef *KeyReference `json:"configMapRef,omitempty"`

	// Owner of the file.
	// +kubebuilder:default=root
	// +kubebuilder:validation:Pattern=`^[a-z_][a-z0-9_-]*$`
	// +optional
	Owner string `json:"owner,omitempty"`

	// Group of the file.
	// +kubebuilder:default=root
	// +kubebuilder:validation:Pattern=`^[a-z_][a-z0-9_-]*$`
	// +optional
	Group string `json:"group,omitempty"`

	// Mode is the file's permissions, in octal.
	// +kubebuilder:default="0600"
	// +kubebuilder:validation:Pattern=`^0[0-7]{3}$`
	// +optional
	Mode string `json:"mode,omitempty"`
}

// KubeadmJoin configures how hosts join the cluster the operator runs in.
// +kubebuilder:validation:XValidation:rule="!has(self.versions) || !has(self.installPackages) || self.installPackages",message="versions needs installPackages"
// +kubebuilder:validation:XValidation:rule="!has(self.kubernetesPackages) || !has(self.installPackages) || self.installPackages",message="kubernetesPackages needs installPackages"
// +kubebuilder:validation:XValidation:rule="!has(self.proxy) || !has(self.installPackages) || self.installPackages",message="proxy needs installPackages"
// +kubebuilder:validation:XValidation:rule="!has(self.images) || !has(self.installPackages) || self.installPackages",message="images needs installPackages"
type KubeadmJoin struct {
	// APIServerEndpoint is the `host:port` of the Kubernetes API server the hosts join.
	// When unset, it is read from the `cluster-info` ConfigMap in the `kube-public`
	// namespace, which kubeadm creates.
	// +kubebuilder:validation:Pattern=`^[^:/\s]+:[0-9]{1,5}$`
	// +optional
	APIServerEndpoint string `json:"apiServerEndpoint,omitempty"`

	// InstallPackages prepares the host first: swap off, kernel modules and sysctls,
	// containerd, and kubeadm and kubelet of the cluster's minor version from
	// pkgs.k8s.io or KubernetesPackages. It supports Debian, Ubuntu, Rocky Linux and AlmaLinux
	// 9 and 10, Fedora 44 and 45, and openSUSE Leap 16.1. Set it to false when the image or a playbook already provides them.
	// +kubebuilder:default=true
	// +optional
	InstallPackages *bool `json:"installPackages,omitempty"`

	// Versions are what InstallPackages installs. When unset, hosts get the newest patch of
	// the cluster's minor version, and the newest containerd of its package sources. Hosts that joined
	// already keep theirs.
	// +optional
	Versions *NodeVersions `json:"versions,omitempty"`

	// KubernetesPackages is where InstallPackages gets kubeadm and kubelet from. The default
	// is the operator's, which is pkgs.k8s.io if nothing else was configured.
	// +optional
	KubernetesPackages *KubernetesPackages `json:"kubernetesPackages,omitempty"`

	// Proxy is the HTTP proxy through which InstallPackages downloads packages, and
	// containerd pulls images. The default is the operator's, which is none if nothing else was
	// configured. Hosts always reach the API server directly.
	// +optional
	Proxy *Proxy `json:"proxy,omitempty"`

	// Images is where containerd gets images from, when InstallPackages installs it. The default is
	// the operator's, which is the registries in the images' names if nothing else was configured.
	// +optional
	Images *ImageSources `json:"images,omitempty"`

	// Labels are added to the nodes. With VMNodePoolRef, the pool's labels are added
	// too.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// IgnorePreflightErrors are kubeadm preflight checks whose errors become warnings.
	// +optional
	IgnorePreflightErrors []string `json:"ignorePreflightErrors,omitempty"`
}

// K3sJoin configures how hosts join the k3s cluster the operator runs in.
type K3sJoin struct {
	// ServerURL is the address of a k3s server, or of what stands in front of several, for example
	// `https://k3s.example.com:6443`. The hosts must reach it.
	// +kubebuilder:validation:Pattern=`^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?$`
	// +kubebuilder:validation:MaxLength=300
	ServerURL string `json:"serverURL"`

	// Version of k3s, for example `1.36.8+k3s1`. Its minor version must be the cluster's.
	// `Cluster` is the API server's own version. When unset, hosts get that too, but nodes that
	// joined already aren't outdated when the cluster gets another one.
	// +kubebuilder:validation:Pattern=`^(Cluster|[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\+k3s[0-9]{1,3})$`
	// +optional
	Version string `json:"version,omitempty"`

	// DownloadURL is where hosts get k3s from: the file `v<version>/k3s` below it, and the checksums
	// `v<version>/sha256sum-amd64.txt`. The default is the project's releases on GitHub. A host that has the
	// version in /usr/local/bin/k3s already downloads nothing.
	// +kubebuilder:validation:Pattern=`^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?(/[a-zA-Z0-9._~-]+)*/?$`
	// +kubebuilder:validation:MaxLength=500
	// +optional
	DownloadURL string `json:"downloadURL,omitempty"`

	// Proxy is the HTTP proxy for that download and for the images. The default is the operator's.
	// Hosts always reach the server directly.
	// +optional
	Proxy *Proxy `json:"proxy,omitempty"`

	// Images is where k3s gets images from. The default is the operator's.
	// +optional
	Images *ImageSources `json:"images,omitempty"`

	// Labels are added to the nodes. With VMNodePoolRef, the pool's labels are added too.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
}

// RKE2Join configures how hosts join the RKE2 cluster the operator runs in.
type RKE2Join struct {
	// ServerURL is the address of an RKE2 server, or of what stands in front of several, for example
	// `https://rke2.example.com:9345`. Nodes register at
	// port 9345, not at the API server's 6443. The hosts must reach both.
	// +kubebuilder:validation:Pattern=`^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?$`
	// +kubebuilder:validation:MaxLength=300
	ServerURL string `json:"serverURL"`

	// Version of RKE2, for example `1.36.8+rke2r1`. Its minor version must be the cluster's.
	// `Cluster` is the API server's own version. When unset, hosts get that too, but nodes that
	// joined already aren't outdated when the cluster gets another one.
	// +kubebuilder:validation:Pattern=`^(Cluster|[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\+rke2r[0-9]{1,3})$`
	// +optional
	Version string `json:"version,omitempty"`

	// DownloadURL is where hosts get RKE2 from: the file `v<version>/rke2.linux-amd64.tar.gz` below it, and the checksums
	// `v<version>/sha256sum-amd64.txt`. The default is the project's releases on GitHub. A host that has the
	// version in /usr/local/bin/rke2 already downloads nothing.
	// +kubebuilder:validation:Pattern=`^https://[a-zA-Z0-9.-]+(:[0-9]{1,5})?(/[a-zA-Z0-9._~-]+)*/?$`
	// +kubebuilder:validation:MaxLength=500
	// +optional
	DownloadURL string `json:"downloadURL,omitempty"`

	// Proxy is the HTTP proxy for that download and for the images. The default is the operator's.
	// Hosts always reach the server directly.
	// +optional
	Proxy *Proxy `json:"proxy,omitempty"`

	// Images is where RKE2 gets images from. The default is the operator's.
	// +optional
	Images *ImageSources `json:"images,omitempty"`

	// Labels are added to the nodes. With VMNodePoolRef, the pool's labels are added too.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
}

// KubernetesPackages is an apt, dnf or zypper repository with the packages of Kubernetes.
// +kubebuilder:validation:XValidation:rule="self.url.startsWith('https://') || has(self.key)",message="a url without https needs the key"
type KubernetesPackages struct {
	// URL of the repository, for example `https://mirror.example.com/kubernetes/{minor}/deb`.
	// `{minor}` stands for the cluster's minor version, such as `v1.36`, and `{type}` for `deb` or
	// `rpm`, whichever the host uses. The hosts must trust the server's certificate.
	// +kubebuilder:validation:Pattern=`^https?://[a-zA-Z0-9.-]+(:[0-9]{1,5})?(/([a-zA-Z0-9._~:%+=-]|\{minor\}|\{type\})*)*$`
	// +kubebuilder:validation:MaxLength=500
	URL string `json:"url"`

	// Key is the public key that the repository is signed with, ASCII-armored. When unset, hosts
	// get it from the repository and trust it: `Release.key`, or `repodata/repomd.xml.key` for the others.
	// +kubebuilder:validation:Pattern=`^\s*-----BEGIN PGP PUBLIC KEY BLOCK-----`
	// +kubebuilder:validation:MaxLength=50000
	// +optional
	Key string `json:"key,omitempty"`
}

// ImageSources are where containerd gets images from.
type ImageSources struct {
	// Pause is the image of the container that keeps a pod's network, for example
	// `registry.example.com/pause:3.10.1`. The default is containerd's own, from registry.k8s.io.
	// +kubebuilder:validation:Pattern=`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$`
	// +kubebuilder:validation:MaxLength=500
	// +optional
	Pause string `json:"pause,omitempty"`

	// Mirrors are asked first for the images of a registry. When a mirror doesn't have an image or
	// can't be reached, containerd asks the registry itself.
	// +kubebuilder:validation:MaxItems=50
	// +listType=map
	// +listMapKey=registry
	// +optional
	Mirrors []RegistryMirror `json:"mirrors,omitempty"`
}

// RegistryMirror is a server that has the images of a registry.
type RegistryMirror struct {
	// Registry as it is in the images' names, for example `registry.k8s.io` or `docker.io`. `*` is
	// every registry without a mirror of its own.
	// +kubebuilder:validation:Pattern=`^(\*|[a-zA-Z0-9][a-zA-Z0-9.-]*(:[0-9]{1,5})?)$`
	// +kubebuilder:validation:MaxLength=253
	Registry string `json:"registry"`

	// URL of the mirror, for example `https://mirror.example.com`. With a path, it is the complete
	// address of the registry's API, for example `https://mirror.example.com/v2/k8s`.
	// +kubebuilder:validation:Pattern=`^https?://[a-zA-Z0-9.-]+(:[0-9]{1,5})?(/[a-zA-Z0-9._~-]+)*/?$`
	// +kubebuilder:validation:MaxLength=500
	URL string `json:"url"`

	// CA is the certificate (PEM) of the authority that signed the mirror's certificate, when the hosts
	// don't trust it already.
	// +kubebuilder:validation:Pattern=`^\s*-----BEGIN CERTIFICATE-----`
	// +kubebuilder:validation:MaxLength=50000
	// +optional
	CA string `json:"ca,omitempty"`
}

// Proxy is an HTTP proxy.
type Proxy struct {
	// URL of the proxy, for example `http://proxy.example.com:3128`. It is used for http and https.
	// A login belongs in LoginSecretRef.
	// +kubebuilder:validation:Pattern=`^https?://[a-zA-Z0-9.-]+(:[0-9]{1,5})?/?$`
	// +kubebuilder:validation:MaxLength=300
	URL string `json:"url"`

	// NoProxy are names, domains (`.example.com`), IP addresses and networks (`192.0.2.0/24`) that hosts
	// reach directly. The API server is always one of them. apt only knows names and addresses.
	// +kubebuilder:validation:MaxItems=100
	// +kubebuilder:validation:items:Pattern=`^[a-zA-Z0-9.:/-]+$`
	// +kubebuilder:validation:items:MaxLength=253
	// +listType=set
	// +optional
	NoProxy []string `json:"noProxy,omitempty"`

	// LoginSecretRef is a Secret in the operator's namespace with the keys `username` and `password`,
	// for a proxy that needs a login.
	// +optional
	LoginSecretRef *ProxyLoginReference `json:"loginSecretRef,omitempty"`
}

// ProxyLoginReference names the Secret with a proxy's login.
type ProxyLoginReference struct {
	// Name of the Secret.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// SameAsCluster as a version is the API server's own.
const SameAsCluster = "Cluster"

// LatestPatch as a version is the newest patch version of the API server's minor version.
const LatestPatch = "Latest"

// NodeVersions are the versions of the packages a node gets.
// +kubebuilder:validation:XValidation:rule="!has(self.minAge) || has(self.kubernetes) && self.kubernetes == 'Latest'",message="minAge needs kubernetes: Latest"
// +kubebuilder:validation:XValidation:rule="!has(self.minAge) || duration(self.minAge) >= duration('0s')",message="minAge can't be negative"
type NodeVersions struct {
	// Kubernetes is the version of kubeadm and kubelet, for example `1.36.4`. Its minor
	// version must be the cluster's. `Cluster` is the API server's own version. `Latest` is the
	// newest patch version of the cluster's minor version; the operator must be allowed to
	// look for it.
	// +kubebuilder:validation:Pattern=`^(Cluster|Latest|[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})$`
	// +optional
	Kubernetes string `json:"kubernetes,omitempty"`

	// MinAge is how long the operator must have known a version before `Latest` takes it, in
	// case it has a problem. The default is 168h, a week.
	// +optional
	MinAge *metav1.Duration `json:"minAge,omitempty"`

	// Containerd is the version of containerd, for example `2.2.1`. The host's package sources
	// must have it.
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`
	// +optional
	Containerd string `json:"containerd,omitempty"`
}

// HostState is where a host is in its configuration.
// +kubebuilder:validation:Enum=Pending;Running;Configured;Failed
type HostState string

// Host states.
const (
	// HostPending means the host waits for a run.
	HostPending HostState = "Pending"
	// HostRunning means Ansible is running on the host.
	HostRunning HostState = "Running"
	// HostConfigured means the last run succeeded with the current configuration.
	HostConfigured HostState = "Configured"
	// HostFailed means the last run failed; it is retried later.
	HostFailed HostState = "Failed"
)

// HostStatus is the observed state of a host.
type HostStatus struct {
	// Name of the host.
	Name string `json:"name"`

	// Address the host was last configured at.
	Address string `json:"address"`

	// State is where the host is in its configuration.
	State HostState `json:"state"`

	// ConfigHash identifies the configuration the last run applied. A Pending host has it only
	// when that run succeeded.
	// +optional
	ConfigHash string `json:"configHash,omitempty"`

	// LastRunTime is when the last run on the host finished.
	// +optional
	LastRunTime *metav1.Time `json:"lastRunTime,omitempty"`

	// NodeReady is whether the host's Kubernetes node is Ready. It is only set with
	// KubeadmJoin.
	// +optional
	NodeReady *bool `json:"nodeReady,omitempty"`

	// DrainStartedAt is since when the host's node is kept free of pods for a changed
	// configuration, with `rollout.drain`. It's unset when pods can go to the node again.
	// +optional
	DrainStartedAt *metav1.Time `json:"drainStartedAt,omitempty"`

	// Message explains the state.
	// +optional
	Message string `json:"message,omitempty"`
}

// HostConfigRun is a run in progress.
type HostConfigRun struct {
	// JobName is the Job that runs Ansible, in the operator's namespace.
	JobName string `json:"jobName"`

	// ConfigHash identifies the configuration the run applies.
	ConfigHash string `json:"configHash"`

	// Hosts are the names of the hosts the run configures.
	Hosts []string `json:"hosts"`

	// BootstrapTokenID is the ID (not the secret) of the run's kubeadm bootstrap token.
	// +optional
	BootstrapTokenID string `json:"bootstrapTokenID,omitempty"`
}

// KubernetesVersions are what the operator knows about the newest patch versions.
type KubernetesVersions struct {
	// Version is what new nodes get.
	// +optional
	Version string `json:"version,omitempty"`

	// Waiting are newer versions that the operator hasn't known for `minAge` yet.
	// +optional
	Waiting []WaitingVersion `json:"waiting,omitempty"`

	// CheckedAt is when the operator last looked for new versions.
	// +optional
	CheckedAt *metav1.Time `json:"checkedAt,omitempty"`

	// Message says why the last check failed.
	// +optional
	Message string `json:"message,omitempty"`
}

// WaitingVersion is a version that nodes don't get yet.
type WaitingVersion struct {
	// Version of Kubernetes.
	Version string `json:"version"`

	// Since is when the operator first saw it.
	Since metav1.Time `json:"since"`
}

// HostConfigStatus is the observed state of a HostConfig.
type HostConfigStatus struct {
	// Hosts are the hosts and their state.
	// +listType=map
	// +listMapKey=name
	// +optional
	Hosts []HostStatus `json:"hosts,omitempty"`

	// Summary is the number of configured hosts out of all hosts, for example `2/3`.
	// +optional
	Summary string `json:"summary,omitempty"`

	// Runs counts the runs started so far; it numbers the Jobs.
	// +optional
	Runs int64 `json:"runs,omitempty"`

	// CurrentRun is the run in progress, the oldest one if there are several.
	// +optional
	CurrentRun *HostConfigRun `json:"currentRun,omitempty"`

	// MoreRuns are other runs in progress, for hosts that were new while CurrentRun was going on.
	// +listType=atomic
	// +optional
	MoreRuns []HostConfigRun `json:"moreRuns,omitempty"`

	// KubernetesVersions has the version that `versions.kubernetes: Latest` stands for.
	// +optional
	KubernetesVersions *KubernetesVersions `json:"kubernetesVersions,omitempty"`

	// Conditions describe the state. `Ready` is true when every host is configured
	// and, with KubeadmJoin, its node is Ready.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// HostConfig configures remote hosts over SSH with Ansible and can join them to the
// cluster with kubeadm. Each run is a Job in the operator's namespace.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 40 && self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="the name must be a DNS label of at most 40 characters: Job names are built from it"
// +kubebuilder:resource:scope=Cluster,shortName=hc,categories=pvekit
// +kubebuilder:printcolumn:name="Hosts",type=string,JSONPath=`.status.summary`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type HostConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   HostConfigSpec   `json:"spec,omitempty"`
	Status HostConfigStatus `json:"status,omitempty"`
}

// HostConfigList is a list of HostConfigs.
// +kubebuilder:object:root=true
type HostConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []HostConfig `json:"items"`
}
