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

	// ISOStorage is the Proxmox storage the operator uploads each VM's cloud-init ISO
	// to, on the VM's node. It must allow the `iso` content type. Each ISO is a few
	// kilobytes and is deleted with its VM, so a small, dedicated storage is enough.
	// +kubebuilder:validation:MinLength=1
	ISOStorage string `json:"isoStorage"`

	// Network configures the VM's first network interface, net0, which replaces the
	// template's (with a new MAC address). The interface gets its address from DHCP.
	// +kubebuilder:default={}
	// +optional
	Network NetworkSpec `json:"network,omitempty"`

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
	// kubeadm and kubelet. VMNodePools that use this config then also add VMs for pods
	// that can't be scheduled.
	// +optional
	Kubernetes *KubernetesJoin `json:"kubernetes,omitempty"`

	// Tags are added to every VM in Proxmox, next to the operator's own tags.
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9_][a-z0-9_.+-]*$`
	// +optional
	Tags []string `json:"tags,omitempty"`
}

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
// their storage and network, and their cloud-init. It is to a VMNodePool what a NodeClass
// is to a NodePool in Karpenter.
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
