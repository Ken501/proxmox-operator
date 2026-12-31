package v1alpha1

import (
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VMTemplateSpec describes a Proxmox VM template that the operator builds from a
// distribution's cloud image.
type VMTemplateSpec struct {
	// Image is the cloud image. Another checksum builds a new template, which replaces
	// the old one once it's done.
	Image TemplateImage `json:"image"`

	// Storage is the Proxmox storage for the template's disk. It must allow the `images`
	// content type. It can't be changed: create another VMTemplate instead.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="storage can't be changed: create another VMTemplate"
	// +kubebuilder:validation:Pattern=`^[a-zA-Z][a-zA-Z0-9_.-]*[a-zA-Z0-9]$`
	// +kubebuilder:validation:MaxLength=100
	Storage string `json:"storage"`

	// ImageStorage is the Proxmox storage that nodes download the image to. It must allow
	// the `import` content type. The image is deleted once the templates are built, if the
	// token may delete on the storage.
	// +kubebuilder:validation:Pattern=`^[a-zA-Z][a-zA-Z0-9_.-]*[a-zA-Z0-9]$`
	// +kubebuilder:validation:MaxLength=100
	ImageStorage string `json:"imageStorage"`

	// CPUType is the Proxmox CPU type of the template, for example `x86-64-v2-AES` or `host`. VMs get
	// it unless their VMNodePool sets another. It counts for templates built from now on. When
	// unset, Proxmox uses a basic model that much of today's software doesn't run on.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=100
	// +optional
	CPUType string `json:"cpuType,omitempty"`

	// Nodes are the Proxmox nodes that get a template. When unset, one node does if Storage is
	// shared, and every node that has Storage does if it isn't.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=63
	// +listType=set
	// +optional
	Nodes []string `json:"nodes,omitempty"`

	// Prepare, when set, starts the new VM once and lets cloud-init change it, for example to
	// install packages, before it becomes a template. A change builds a new template, which
	// replaces the old one once it's done.
	// +optional
	Prepare *TemplatePreparation `json:"prepare,omitempty"`
}

// TemplatePreparation is what happens in a VM before it becomes a template.
type TemplatePreparation struct {
	// UserData is a cloud-config document (it must start with `#cloud-config`). The operator adds
	// the QEMU guest agent. When a command in `runcmd` fails, so does the build. Don't put
	// secrets in it.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=65536
	// +kubebuilder:validation:XValidation:rule="self.startsWith('#cloud-config')",message="userData must start with #cloud-config"
	UserData string `json:"userData"`

	// ISOStorage is the Proxmox storage for the ISO with UserData, which is deleted afterwards. It
	// must allow the `iso` content type.
	// +kubebuilder:validation:Pattern=`^[a-zA-Z][a-zA-Z0-9_.-]*[a-zA-Z0-9]$`
	// +kubebuilder:validation:MaxLength=100
	ISOStorage string `json:"isoStorage"`

	// Network is where the VM gets its address, from DHCP, and downloads packages.
	// +kubebuilder:default={}
	// +optional
	Network NetworkSpec `json:"network,omitempty"`

	// Cores is the number of CPU cores that the VM has while it's prepared.
	// +kubebuilder:default=2
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=512
	// +optional
	Cores int32 `json:"cores,omitempty"`

	// Memory that the VM has while it's prepared, a whole number of MiB.
	// +kubebuilder:default="2Gi"
	// +optional
	Memory *resource.Quantity `json:"memory,omitempty"`

	// DiskSize grows the disk first, when the image's is smaller. VMs can't have a smaller disk than
	// the template. A whole number of MiB.
	// +optional
	DiskSize *resource.Quantity `json:"diskSize,omitempty"`

	// Timeout is how long it may take, from the VM's start.
	// +kubebuilder:default="30m"
	// +optional
	Timeout *metav1.Duration `json:"timeout,omitempty"`
}

// TemplateImage is a disk image on a web server.
type TemplateImage struct {
	// URL of the image. A Proxmox node downloads it.
	// +kubebuilder:validation:Pattern=`^https://[^\s/?#@]+/\S+$`
	// +kubebuilder:validation:MaxLength=2048
	URL string `json:"url"`

	// Checksum of the image, `sha256:` or `sha512:` and the hexadecimal digits. An image that
	// doesn't match is never used.
	// +kubebuilder:validation:Pattern=`^(sha256:[0-9a-f]{64}|sha512:[0-9a-f]{128})$`
	Checksum string `json:"checksum"`

	// Format of the image. Most cloud images are qcow2, also when they are called `.img`.
	// +kubebuilder:default=qcow2
	// +kubebuilder:validation:Enum=qcow2;raw;vmdk
	// +optional
	Format string `json:"format,omitempty"`
}

// TemplatePhase says how far the template on one node is.
// +kubebuilder:validation:Enum=Downloading;Importing;Preparing;Converting;Ready;Failed;Deleting
type TemplatePhase string

// The phases of a template.
const (
	TemplatePhaseDownloading TemplatePhase = "Downloading"
	TemplatePhaseImporting   TemplatePhase = "Importing"
	TemplatePhasePreparing   TemplatePhase = "Preparing"
	TemplatePhaseConverting  TemplatePhase = "Converting"
	TemplatePhaseReady       TemplatePhase = "Ready"
	TemplatePhaseFailed      TemplatePhase = "Failed"
	TemplatePhaseDeleting    TemplatePhase = "Deleting"
)

// BuiltTemplate is a template that the operator builds, or has built, on a node.
type BuiltTemplate struct {
	// Node is the Proxmox node.
	Node string `json:"node"`

	// VMID of the template, once it has one.
	// +optional
	VMID int32 `json:"vmid,omitempty"`

	// Checksum of the image it's built from.
	Checksum string `json:"checksum"`

	// Preparation identifies the `prepare` it's built with, when there is one.
	// +optional
	Preparation string `json:"preparation,omitempty"`

	// Phase says how far it is.
	Phase TemplatePhase `json:"phase"`

	// Task is the Proxmox task that is running for it.
	// +optional
	Task string `json:"task,omitempty"`

	// Message explains the phase, for example why the build failed.
	// +optional
	Message string `json:"message,omitempty"`

	// Since is when the phase began.
	// +optional
	Since *metav1.Time `json:"since,omitempty"`
}

// VMTemplateStatus is the observed state of a VMTemplate.
type VMTemplateStatus struct {
	// Templates are the templates in Proxmox, also older ones that are about to go.
	// +listType=atomic
	// +optional
	Templates []BuiltTemplate `json:"templates,omitempty"`

	// Conditions describe the state. `Ready` is true when every node has a template of the
	// current image.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// VMTemplate is a Proxmox VM template that the operator builds from a cloud image. In Proxmox,
// the template has the VMTemplate's name, so CloudInitConfigs select it with `template.name`.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=vmt,categories=pvekit
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 50",message="the name may have at most 50 characters"
// +kubebuilder:printcolumn:name="Storage",type=string,JSONPath=`.spec.storage`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type VMTemplate struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   VMTemplateSpec   `json:"spec,omitempty"`
	Status VMTemplateStatus `json:"status,omitempty"`
}

// VMTemplateList is a list of VMTemplates.
// +kubebuilder:object:root=true
type VMTemplateList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VMTemplate `json:"items"`
}
