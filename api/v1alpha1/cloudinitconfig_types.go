package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CloudInitConfigSpec describes how the VMs of a VMNodePool are built: the template they
// are cloned from, where their disks and cloud-init data go, their network, and what
// cloud-init does on first boot.
// +kubebuilder:validation:XValidation:rule="!has(self.userData) || self.userData.startsWith('#cloud-config')",message="userData must be a cloud-config document starting with #cloud-config"
type CloudInitConfigSpec struct {
	// Template selects the Proxmox VM template the VMs are cloned from. The template
	// must have cloud-init installed; its own cloud-init drive is replaced by the
	// operator's ISO.
	Template TemplateSelector `json:"template"`

	// Storage is the Proxmox storage the cloned disks are written to. It must allow
	// the `images` content type and be available on every node VMs are placed on.
	// +kubebuilder:validation:MinLength=1
	Storage string `json:"storage"`

	// CloneMode is how VMs get their disks. Full copies the template's. Linked only stores what a
	// VM changes: VMs are created at once, but need the template for as long as they exist, and
	// Storage must be the one that the template is on.
	// +kubebuilder:default=Full
	// +optional
	CloneMode CloneMode `json:"cloneMode,omitempty"`

	// ISOStorage is the Proxmox storage the operator uploads each VM's cloud-init ISO
	// to, on the VM's node. It must allow the `iso` content type. Each ISO is a few
	// kilobytes and is deleted with its VM, so a small, dedicated storage is enough.
	// +kubebuilder:validation:MinLength=1
	ISOStorage string `json:"isoStorage"`

	// Network configures the VM's first network interface, net0, which replaces the
	// template's (with a new MAC address). The interface gets its address from DHCP, or
	// from a range, see IPv4.
	// +kubebuilder:default={}
	// +optional
	Network VMNetworkSpec `json:"network,omitempty"`

	// ExtraNetworks are more network interfaces, net1 and on, for example for storage. The
	// default route, the VM's address in the status and its Kubernetes node's stay those of
	// Network.
	// +kubebuilder:validation:MaxItems=7
	// +listType=atomic
	// +optional
	ExtraNetworks []ExtraNetworkSpec `json:"extraNetworks,omitempty"`

	// Firewall filters the traffic of the VMs in Proxmox, on all their interfaces. It only
	// works while the firewall is on for the whole Proxmox cluster.
	// +optional
	Firewall *Firewall `json:"firewall,omitempty"`

	// User is the name of the default user cloud-init creates. When unset, the
	// image's default user is kept (for example `ubuntu` on Ubuntu cloud images).
	// +kubebuilder:validation:Pattern=`^[a-z_][a-z0-9_-]*$`
	// +kubebuilder:validation:MaxLength=32
	// +optional
	User string `json:"user,omitempty"`

	// SSHAuthorizedKeys are public keys added to the default user.
	// +optional
	SSHAuthorizedKeys []string `json:"sshAuthorizedKeys,omitempty"`

	// UserData is a cloud-config document (it must start with `#cloud-config`) that
	// cloud-init runs on first boot. The operator adds the hostname, the user, the
	// SSH keys and, when Kubernetes is set, the steps that join the cluster. Its own
	// commands run after the ones in this document.
	// +optional
	UserData string `json:"userData,omitempty"`

	// InstallGuestAgent makes cloud-init install and start the QEMU guest agent
	// (package qemu-guest-agent) on first boot. The operator reads each VM's
	// addresses from the agent and counts a VM as Ready only once the agent reports
	// one. Set it to false when the template's image already runs the agent.
	// +kubebuilder:default=true
	// +optional
	InstallGuestAgent *bool `json:"installGuestAgent,omitempty"`

	// Kubernetes, when set, makes every VM join this Kubernetes cluster as a node
	// with `kubeadm join`. The image or UserData must install a container runtime,
	// kubeadm and kubelet. Planned: it has no effect yet. Use a HostConfig to join VMs.
	// +optional
	Kubernetes *KubernetesJoin `json:"kubernetes,omitempty"`

	// Tags are added to every VM in Proxmox, next to the operator's own tags.
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9_][a-z0-9_.+-]*$`
	// +optional
	Tags []string `json:"tags,omitempty"`
}

// CloneMode is how a VM's disks are made from its template's.
// +kubebuilder:validation:Enum=Full;Linked
type CloneMode string

const (
	// CloneFull copies the template's disks.
	CloneFull CloneMode = "Full"
	// CloneLinked shares the template's data.
	CloneLinked CloneMode = "Linked"
)

// TemplateSelector selects a Proxmox VM template by name or by VMID.
// +kubebuilder:validation:XValidation:rule="has(self.name) != has(self.vmid)",message="set exactly one of name or vmid"
type TemplateSelector struct {
	// Name of the template. Several templates may share a name, for example one per
	// Proxmox node; the operator then clones the one on the VM's node, and otherwise
	// any of them.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Name string `json:"name,omitempty"`

	// VMID of the template.
	// +kubebuilder:validation:Minimum=100
	// +optional
	VMID *int32 `json:"vmid,omitempty"`
}

// NetworkSpec configures a VM network interface.
// +kubebuilder:validation:XValidation:rule="!has(self.mtu) || !has(self.model) || self.model == 'virtio'",message="mtu needs the model virtio"
type NetworkSpec struct {
	// Bridge is the Proxmox bridge the interface is attached to.
	// +kubebuilder:default=vmbr0
	// +kubebuilder:validation:Pattern=`^[a-zA-Z][a-zA-Z0-9_.-]*$`
	// +optional
	Bridge string `json:"bridge,omitempty"`

	// VLAN is the VLAN tag of the interface. Unset means untagged.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=4094
	// +optional
	VLAN *int32 `json:"vlan,omitempty"`

	// Model is the emulated network card.
	// +kubebuilder:default=virtio
	// +kubebuilder:validation:Enum=virtio;e1000;e1000e;rtl8139;vmxnet3
	// +optional
	Model string `json:"model,omitempty"`

	// MTU is the largest packet that the interface sends, for example 9000 on a storage
	// network. The bridge must allow it. Unset means 1500, or what DHCP says.
	// +kubebuilder:validation:Minimum=576
	// +kubebuilder:validation:Maximum=65520
	// +optional
	MTU *int32 `json:"mtu,omitempty"`
}

// VMNetworkSpec configures the first network interface of a VMNodePool's VMs.
type VMNetworkSpec struct {
	NetworkSpec `json:",inline"`

	// IPv4, when set, gives each VM a static address from a range, instead of one from DHCP.
	// +optional
	IPv4 *IPv4Spec `json:"ipv4,omitempty"`
}

// ExtraNetworkSpec configures another network interface.
type ExtraNetworkSpec struct {
	NetworkSpec `json:",inline"`

	// IPv4 has the static addresses of the interface.
	IPv4 ExtraIPv4Spec `json:"ipv4"`
}

// ExtraIPv4Spec is a range of static addresses in a network without a router for the VMs.
type ExtraIPv4Spec struct {
	// Addresses are the addresses that VMs get: single ones, and ranges such as
	// `198.51.100.100-198.51.100.150`. Nothing else may use them. CloudInitConfigs may share them.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:Pattern=`^[0-9]+(\.[0-9]+){3}(-[0-9]+(\.[0-9]+){3})?$`
	// +listType=atomic
	Addresses []string `json:"addresses"`

	// Prefix is the length of the network's prefix, for example 24.
	// +kubebuilder:validation:Minimum=8
	// +kubebuilder:validation:Maximum=30
	Prefix int32 `json:"prefix"`
}

// IPv4Spec is a range of static addresses and what goes with them.
type IPv4Spec struct {
	// Addresses are the addresses that VMs get: single ones, and ranges such as
	// `192.0.2.100-192.0.2.150`. Nothing else may use them. CloudInitConfigs may share them.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:Pattern=`^[0-9]+(\.[0-9]+){3}(-[0-9]+(\.[0-9]+){3})?$`
	// +listType=atomic
	Addresses []string `json:"addresses"`

	// Prefix is the length of the network's prefix, for example 24.
	// +kubebuilder:validation:Minimum=8
	// +kubebuilder:validation:Maximum=30
	Prefix int32 `json:"prefix"`

	// Gateway is the address of the network's router. VMs never get it.
	// +kubebuilder:validation:Pattern=`^[0-9]+(\.[0-9]+){3}$`
	Gateway string `json:"gateway"`

	// Nameservers are the DNS servers of the VMs. Without any, VMs can't resolve names,
	// unless the image or UserData configures them.
	// +kubebuilder:validation:MaxItems=3
	// +kubebuilder:validation:items:Pattern=`^[0-9]+(\.[0-9]+){3}$`
	// +listType=atomic
	// +optional
	Nameservers []string `json:"nameservers,omitempty"`
}

// KubernetesJoin configures how VMs join the cluster the operator runs in.
type KubernetesJoin struct {
	// APIServerEndpoint is the `host:port` of the Kubernetes API server the VMs join.
	// When unset, the operator reads it from the `cluster-info` ConfigMap in the
	// `kube-public` namespace, which kubeadm creates.
	// +kubebuilder:validation:Pattern=`^[^:/\s]+:[0-9]{1,5}$`
	// +optional
	APIServerEndpoint string `json:"apiServerEndpoint,omitempty"`

	// TokenTTL is how long each VM's bootstrap token stays valid. The VM must join
	// within this time; the operator deletes the token as soon as the node joins.
	// +kubebuilder:default="1h"
	// +optional
	TokenTTL *metav1.Duration `json:"tokenTTL,omitempty"`
}

// CloudInitConfigStatus is the observed state of a CloudInitConfig.
type CloudInitConfigStatus struct {
	// Templates are the Proxmox templates that match spec.template, one per node.
	// +optional
	Templates []TemplateRef `json:"templates,omitempty"`

	// Conditions describe the config's state. `Ready` is true when the templates
	// and storages exist and the operator can use them.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// TemplateRef is a Proxmox template on a node.
type TemplateRef struct {
	// Node is the Proxmox node the template is on.
	Node string `json:"node"`

	// VMID of the template.
	VMID int32 `json:"vmid"`
}

// CloudInitConfig describes how VMs are built: the template they are cloned from,
// their storage and network, and their cloud-init.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=cic,categories=pvekit
// +kubebuilder:printcolumn:name="Template",type=string,JSONPath=`.spec.template.name`
// +kubebuilder:printcolumn:name="Storage",type=string,JSONPath=`.spec.storage`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type CloudInitConfig struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   CloudInitConfigSpec   `json:"spec,omitempty"`
	Status CloudInitConfigStatus `json:"status,omitempty"`
}

// CloudInitConfigList is a list of CloudInitConfigs.
// +kubebuilder:object:root=true
type CloudInitConfigList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []CloudInitConfig `json:"items"`
}

// Firewall has the rules for a VM's traffic. The first rule that fits decides.
type Firewall struct {
	// DefaultIn is what happens to incoming traffic that no rule is about.
	// +kubebuilder:default=Drop
	// +optional
	DefaultIn FirewallAction `json:"defaultIn,omitempty"`

	// DefaultOut is what happens to outgoing traffic that no rule is about.
	// +kubebuilder:default=Accept
	// +optional
	DefaultOut FirewallAction `json:"defaultOut,omitempty"`

	// Rules in the order in which they count.
	// +kubebuilder:validation:MaxItems=50
	// +listType=atomic
	// +optional
	Rules []FirewallRule `json:"rules,omitempty"`
}

// FirewallAction is what happens to traffic. Reject tells the sender, Drop doesn't.
// +kubebuilder:validation:Enum=Accept;Drop;Reject
type FirewallAction string

const (
	// FirewallAccept lets traffic through.
	FirewallAccept FirewallAction = "Accept"
	// FirewallDrop discards traffic.
	FirewallDrop FirewallAction = "Drop"
	// FirewallReject discards traffic and tells the sender.
	FirewallReject FirewallAction = "Reject"
)

// FirewallDirection is from the VM's point of view.
// +kubebuilder:validation:Enum=In;Out
type FirewallDirection string

const (
	// FirewallIn is traffic to the VM.
	FirewallIn FirewallDirection = "In"
	// FirewallOut is traffic from the VM.
	FirewallOut FirewallDirection = "Out"
)

// FirewallRule says what happens to some traffic. Without Protocol and Peers it's about all of it.
// +kubebuilder:validation:XValidation:rule="!has(self.ports) || size(self.ports) == 0 || (has(self.protocol) && self.protocol in ['tcp', 'udp', 'sctp'])",message="ports need the protocol tcp, udp or sctp"
type FirewallRule struct {
	// Direction is In for traffic to the VM, or Out.
	// +kubebuilder:default=In
	// +optional
	Direction FirewallDirection `json:"direction,omitempty"`

	// +kubebuilder:default=Accept
	// +optional
	Action FirewallAction `json:"action,omitempty"`

	// +kubebuilder:validation:Enum=tcp;udp;sctp;icmp;ipv6-icmp;esp;ah;gre
	// +optional
	Protocol string `json:"protocol,omitempty"`

	// Ports are the destination ports, each a number or a range such as `30000-32767`.
	// +kubebuilder:validation:MaxItems=7
	// +kubebuilder:validation:items:Pattern=`^[0-9]{1,5}(-[0-9]{1,5})?$`
	// +listType=set
	// +optional
	Ports []string `json:"ports,omitempty"`

	// Peers are the addresses or networks at the other end, all IPv4 or all IPv6. Empty means all.
	// +kubebuilder:validation:MaxItems=50
	// +listType=set
	// +optional
	Peers []string `json:"peers,omitempty"`

	// Comment is shown in Proxmox.
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:Pattern=`^[^\n\r]*$`
	// +optional
	Comment string `json:"comment,omitempty"`
}
