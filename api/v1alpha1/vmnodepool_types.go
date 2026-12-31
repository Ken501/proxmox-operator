package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VMNodePoolSpec describes a pool of identical Proxmox VMs.
// +kubebuilder:validation:XValidation:rule="!has(self.limits) || !has(self.limits.maxVMs) || !has(self.replicas) || self.replicas <= self.limits.maxVMs",message="replicas must not exceed limits.maxVMs"
// +kubebuilder:validation:XValidation:rule="!has(self.scaling) || !has(self.scaling.pendingPods) || !self.scaling.pendingPods || (has(self.limits) && has(self.limits.maxVMs))",message="scaling.pendingPods needs limits.maxVMs"
// +kubebuilder:validation:XValidation:rule="!has(self.vmNameTemplate) || !has(self.vmNamePrefix)",message="set only one of vmNamePrefix and vmNameTemplate"
type VMNodePoolSpec struct {
	// CloudInitConfigRef names the CloudInitConfig the VMs are built from.
	CloudInitConfigRef CloudInitConfigReference `json:"cloudInitConfigRef"`

	// Replicas is the number of VMs in the pool: the operator creates and deletes VMs
	// until it has exactly this many. With Scaling, it is the smallest number.
	// +kubebuilder:default=0
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// VMNames are names for the pool's VMs, for example `worker-4`. A new VM takes the
	// first name in the list that no VM has; when all are taken, it gets a generated
	// name. A VM keeps its name for life: changing the list only affects new VMs.
	// +kubebuilder:validation:MaxItems=200
	// +kubebuilder:validation:items:MaxLength=63
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +listType=set
	// +optional
	VMNames []string `json:"vmNames,omitempty"`

	// VMNamePrefix starts the generated names, which are the prefix, `-` and five
	// random characters: `worker` gives `worker-7xk2p`. Defaults to the VMNodePool's
	// name. Changing it only affects new VMs.
	// +kubebuilder:validation:MaxLength=57
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	// +optional
	VMNamePrefix string `json:"vmNamePrefix,omitempty"`

	// VMNameTemplate makes the generated names from what is known about a VM, for example
	// `{proxmoxNode}-worker-{random}`. The placeholders are `{pool}`, `{config}`, `{cpu}`,
	// `{memory}` (in MiB), `{random}`, `{proxmoxNode}`, `{vmid}` and `{ip}`. It needs
	// `{random}`, `{vmid}` or `{ip}`, so that no two VMs get the same name. With `{ip}`, a VM
	// gets its name at its first boot. Use it instead of VMNamePrefix.
	// Changing it only affects new VMs.
	// +kubebuilder:validation:MaxLength=150
	// +kubebuilder:validation:Pattern=`^([a-z0-9]|\{(pool|config|cpu|memory|random|proxmoxNode|vmid|ip)\})(([-a-z0-9]|\{(pool|config|cpu|memory|random|proxmoxNode|vmid|ip)\})*([a-z0-9]|\{(pool|config|cpu|memory|random|proxmoxNode|vmid|ip)\}))?$`
	// +kubebuilder:validation:XValidation:rule="self.contains('{random}') || self.contains('{vmid}') || self.contains('{ip}')",message="vmNameTemplate needs {random}, {vmid} or {ip}, so that no two VMs get the same name"
	// +optional
	VMNameTemplate string `json:"vmNameTemplate,omitempty"`

	// Limits cap the pool's total size. The operator never creates a VM that would
	// take the pool over any of them.
	// +optional
	Limits *Limits `json:"limits,omitempty"`

	// Scaling adds VMs beyond Replicas, up to Limits.
	// +optional
	Scaling *Scaling `json:"scaling,omitempty"`

	// VM is the size of every VM in the pool.
	VM VMSpec `json:"vm"`

	// Placement chooses the Proxmox nodes the VMs run on.
	// +optional
	Placement Placement `json:"placement,omitempty"`

	// Kubernetes sets the labels and taints of the nodes the VMs register as. It
	// only applies when the CloudInitConfig joins VMs to Kubernetes.
	// +optional
	Kubernetes *KubernetesNode `json:"kubernetes,omitempty"`

	// Disruption controls when the operator removes VMs that aren't needed, and what happens to
	// outdated ones.
	// +kubebuilder:default={}
	// +optional
	Disruption Disruption `json:"disruption,omitempty"`

	// Repair restarts VMs that stay unhealthy, and replaces them when that doesn't help. A VM is
	// unhealthy while its Kubernetes node isn't Ready, when it failed and has no node, or when it had
	// joined and its node was deleted. Without this field, the operator only reports them.
	// +optional
	Repair *Repair `json:"repair,omitempty"`

	// Failover replaces the VMs of a Proxmox node that is offline with new ones on other nodes. The old
	// VMs are deleted when their node is back. Without this field, the pool waits for the node.
	// +optional
	Failover *Failover `json:"failover,omitempty"`
}

// CloudInitConfigReference names a CloudInitConfig.
type CloudInitConfigReference struct {
	// Name of the CloudInitConfig.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// PCIDevice is a PCI device of the Proxmox node that a VM gets for itself.
type PCIDevice struct {
	// Mapping is the name of a PCI resource mapping in Proxmox. The VM gets one of its devices
	// that is free. List it twice for two of them.
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z][A-Za-z0-9_-]+$`
	Mapping string `json:"mapping"`
}

// ExtraDisk is an empty disk that each VM gets besides its boot disk.
type ExtraDisk struct {
	// Name is the disk's serial number, by which the VM finds it as
	// `/dev/disk/by-id/pvekit-<name>`.
	// +kubebuilder:validation:MaxLength=20
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`
	Name string `json:"name"`

	// Size is a whole number of GiB, for example `200Gi`.
	Size resource.Quantity `json:"size"`

	// Storage in Proxmox. When unset, it's that of the CloudInitConfig.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Storage string `json:"storage,omitempty"`

	// SSD tells the VM that the disk is an SSD.
	// +optional
	SSD bool `json:"ssd,omitempty"`

	// Discard passes on which blocks the VM doesn't need any more, so that the storage can
	// free them.
	// +kubebuilder:default=true
	// +optional
	Discard *bool `json:"discard,omitempty"`
}

// Limits cap the total size of a pool. Unset fields have no limit.
type Limits struct {
	// MaxVMs is the most VMs the pool may have.
	// +kubebuilder:validation:Minimum=0
	// +optional
	MaxVMs *int32 `json:"maxVMs,omitempty"`

	// Cores is the most CPU cores the pool's VMs may have in total.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Cores *int32 `json:"cores,omitempty"`

	// Memory is the most memory the pool's VMs may have in total.
	// +optional
	Memory *resource.Quantity `json:"memory,omitempty"`
}

// Scaling adds VMs to a pool beyond its Replicas.
type Scaling struct {
	// PendingPods adds VMs for pods that the scheduler finds no node for, when they would
	// fit on a VM of this pool. It needs Limits.MaxVMs, a HostConfig that joins the VMs to
	// Kubernetes, and the Helm value `scaleForPendingPods`. Disruption says when the
	// VMs go again.
	// +optional
	PendingPods bool `json:"pendingPods,omitempty"`

	// Sizes are other sizes that VMs for pending pods can have, besides the one in VM. For all
	// waiting pods together, the operator takes the VMs that need the least memory and cores.
	// Replicas always have the size in VM.
	// +kubebuilder:validation:MaxItems=10
	// +listType=atomic
	// +optional
	Sizes []VMSize `json:"sizes,omitempty"`
}

// VMSize is a size that a VM can have.
type VMSize struct {
	// Cores is the number of CPU cores.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=512
	Cores int32 `json:"cores"`

	// Memory is the VM's memory, a whole number of MiB.
	Memory resource.Quantity `json:"memory"`
}

// PlannedVMs are VMs of one size that pending pods need.
type PlannedVMs struct {
	VMSize `json:",inline"`

	// Count is how many of them there will be.
	Count int32 `json:"count"`
}

// VMSpec is the size and hardware of a VM.
type VMSpec struct {
	// Cores is the number of CPU cores.
	// +kubebuilder:default=2
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=512
	// +optional
	Cores int32 `json:"cores,omitempty"`

	// Memory is the VM's memory, a whole number of MiB (for example `4Gi` or
	// `3072Mi`).
	Memory resource.Quantity `json:"memory"`

	// DiskSize grows the template's boot disk to this size. Disks are never shrunk;
	// when unset or smaller than the template's disk, the disk keeps its size.
	// +optional
	DiskSize *resource.Quantity `json:"diskSize,omitempty"`

	// ExtraDisks are more, empty disks for each VM. They are deleted with it.
	// +kubebuilder:validation:MaxItems=8
	// +listType=map
	// +listMapKey=name
	// +optional
	ExtraDisks []ExtraDisk `json:"extraDisks,omitempty"`

	// PCIDevices are devices of the Proxmox node that each VM gets for itself, such as a GPU.
	// VMs are only created on Proxmox nodes that have them free.
	// +kubebuilder:validation:MaxItems=8
	// +listType=atomic
	// +optional
	PCIDevices []PCIDevice `json:"pciDevices,omitempty"`

	// CPUType is the Proxmox CPU type, for example `host` or `x86-64-v2-AES`. When
	// unset, the template's CPU type is kept. If that has none either, Proxmox uses
	// a basic model that much of today's software doesn't run on.
	// +kubebuilder:validation:MinLength=1
	// +optional
	CPUType string `json:"cpuType,omitempty"`

	// StartOnBoot starts the VM when its Proxmox node boots.
	// +kubebuilder:default=true
	// +optional
	StartOnBoot *bool `json:"startOnBoot,omitempty"`

	// Tags are added to the VMs in Proxmox, next to the operator's own tags and those of
	// the CloudInitConfig. A change only reaches VMs that are created afterwards.
	// +kubebuilder:validation:items:Pattern=`^[a-z0-9_][a-z0-9_.+-]*$`
	// +optional
	Tags []string `json:"tags,omitempty"`
}

// Placement chooses the Proxmox nodes VMs run on.
type Placement struct {
	// Nodes are the Proxmox nodes VMs may run on. When empty, any node the operator
	// can see may be used.
	// +listType=set
	// +optional
	Nodes []string `json:"nodes,omitempty"`

	// Strategy says which of the Proxmox nodes that can take a new VM gets it. `Spread`, the
	// default, takes the one with the fewest VMs of the pool, then the one with the most free
	// memory. `Pack` takes the one with the most VMs of the pool, as long as the memory of a
	// new one fits. `MostFreeMemory` and `MostFreeCPU` take the one with the most of it left.
	// +optional
	Strategy PlacementStrategy `json:"strategy,omitempty"`

	// Weights prefer some Proxmox nodes over others: one with the weight 3 gets about three
	// times as many of the pool's VMs as one with the weight 1, which is the default. A node with
	// the weight 0 is only used when no other one can be. They only affect new VMs.
	// +kubebuilder:validation:MaxProperties=100
	// +optional
	Weights map[string]NodeWeight `json:"weights,omitempty"`

	// MinFreeMemory is how much memory must stay free on a Proxmox node once a new VM has got
	// its memory. Nodes with less aren't used. `0` only makes sure that the VM fits. When it
	// isn't set, memory isn't checked.
	// +optional
	MinFreeMemory *resource.Quantity `json:"minFreeMemory,omitempty"`

	// MaxVMsPerNode is how many of the pool's VMs may be on one Proxmox node. Nodes that have as
	// many aren't used for new ones. VMs that are being deleted count until they are gone.
	// Lowering it doesn't delete any.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxVMsPerNode *int32 `json:"maxVMsPerNode,omitempty"`
}

// PlacementStrategy says which Proxmox node gets a new VM.
// +kubebuilder:validation:Enum=Spread;Pack;MostFreeMemory;MostFreeCPU
type PlacementStrategy string

// The placement strategies.
const (
	PlacementSpread         PlacementStrategy = "Spread"
	PlacementPack           PlacementStrategy = "Pack"
	PlacementMostFreeMemory PlacementStrategy = "MostFreeMemory"
	PlacementMostFreeCPU    PlacementStrategy = "MostFreeCPU"
)

// NodeWeight is how strongly a Proxmox node is preferred.
// +kubebuilder:validation:Minimum=0
// +kubebuilder:validation:Maximum=100
type NodeWeight int32

// ResourceCount is how many of an extended resource a node offers.
// +kubebuilder:validation:Minimum=1
type ResourceCount int32

// KubernetesNode sets the labels and taints of the nodes VMs register as.
type KubernetesNode struct {
	// Role is the nodes' role, which `kubectl get nodes` shows: `gpu` gives them the
	// label `node-role.kubernetes.io/gpu`. Defaults to `worker`; `""` gives them none.
	// Changing it changes the role of the nodes the pool has. `control-plane` and
	// `master` aren't allowed: they attract pods meant for control plane nodes.
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$`
	// +kubebuilder:validation:XValidation:rule="!(self in ['control-plane', 'master'])",message="control-plane and master are for control plane nodes"
	// +optional
	Role *string `json:"role,omitempty"`

	// Labels are added to every node.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// Taints are added to every node.
	// +optional
	Taints []corev1.Taint `json:"taints,omitempty"`

	// ExtendedResources are what every node will offer to pods once a device plugin runs on it, for
	// example `nvidia.com/gpu: 1`. With it, a pool grows for pods that ask for one before it has a
	// node, and a new node isn't counted as ready for pods before it offers them. The operator
	// only counts on them: offering them is up to the device plugin.
	// +kubebuilder:validation:MaxProperties=8
	// +kubebuilder:validation:XValidation:rule="self.all(n, n.size() <= 253 && n.matches('^[a-z0-9]([-a-z0-9.]*[a-z0-9])?/[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$') && !n.split('/')[0].endsWith('kubernetes.io'))",message="must be names of extended resources, such as nvidia.com/gpu"
	// +optional
	ExtendedResources map[corev1.ResourceName]ResourceCount `json:"extendedResources,omitempty"`
}

// Repair says when unhealthy VMs are repaired.
type Repair struct {
	// After is how long a VM must be unhealthy before it is restarted, and how long that may
	// take to help before the VM is replaced. At least `1m`.
	// +kubebuilder:default="10m"
	// +kubebuilder:validation:Pattern=`^([0-9]{1,6}(s|m|h))+$`
	// +kubebuilder:validation:MaxLength=20
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m')",message="must be at least 1m"
	// +optional
	After string `json:"after,omitempty"`

	// MaxUnhealthy is how many VMs may be unhealthy at the same time for one to be repaired: a
	// number, or a percentage of the pool's VMs, rounded up. With more, the cause is probably
	// something else, such as the network, and the operator repairs none.
	// +kubebuilder:default="40%"
	// +kubebuilder:validation:Pattern=`^([0-9]{1,5}|[0-9]{1,2}%|100%)$`
	// +optional
	MaxUnhealthy string `json:"maxUnhealthy,omitempty"`
}

// Failover says when the VMs of a Proxmox node that is offline are replaced.
type Failover struct {
	// After is how long a VM's Proxmox node must be offline, and its Kubernetes node not Ready, before
	// the VM is replaced. At least `1m`.
	// +kubebuilder:default="10m"
	// +kubebuilder:validation:Pattern=`^([0-9]{1,6}(s|m|h))+$`
	// +kubebuilder:validation:MaxLength=20
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('1m')",message="must be at least 1m"
	// +optional
	After string `json:"after,omitempty"`

	// MaxNodes is how many Proxmox nodes with VMs of the pool may be offline for their VMs to be
	// replaced. With more, the cause is probably the network, and the operator waits.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1000
	// +optional
	MaxNodes int32 `json:"maxNodes,omitempty"`
}

// Disruption controls when the operator removes VMs that aren't needed.
type Disruption struct {
	// ConsolidationPolicy is which nodes the operator removes: only those that run nothing, or
	// also those whose pods all have room on other nodes. It then evicts these pods, one node
	// of the pool at a time.
	// +kubebuilder:default=WhenEmpty
	// +optional
	ConsolidationPolicy ConsolidationPolicy `json:"consolidationPolicy,omitempty"`

	// DeleteEmptyDirData also lets pods with emptyDir volumes be moved off underused nodes. What
	// is in these volumes is lost then. Without it, such a pod keeps its node.
	// +optional
	DeleteEmptyDirData bool `json:"deleteEmptyDirData,omitempty"`

	// ConsolidateAfter is how long a node must run nothing but DaemonSet pods before
	// the operator deletes its VM. It applies to pools with Scaling.PendingPods, which never
	// shrink below Replicas this way. `Never` turns it off.
	// +kubebuilder:default="5m"
	// +kubebuilder:validation:Pattern=`^(([0-9]+(s|m|h))+|Never)$`
	// +optional
	ConsolidateAfter string `json:"consolidateAfter,omitempty"`

	// Outdated is what happens to VMs that were built from an older configuration or template:
	// `Keep` leaves them, `Replace` replaces them one at a time. For that, the pool gets one VM
	// more for a while, which Limits must allow.
	// +kubebuilder:default=Keep
	// +optional
	Outdated OutdatedPolicy `json:"outdated,omitempty"`

	// Budgets limit how many VMs the operator may remove at the same time, and when. Of those
	// that hold at the moment, the strictest counts. Without any, there is no limit. They don't
	// apply to what you ask for yourself, such as fewer Replicas.
	// +listType=atomic
	// +kubebuilder:validation:MaxItems=20
	// +optional
	Budgets []DisruptionBudget `json:"budgets,omitempty"`
}

// ConsolidationPolicy is which nodes the operator removes by itself.
// +kubebuilder:validation:Enum=WhenEmpty;WhenEmptyOrUnderutilized
type ConsolidationPolicy string

const (
	// WhenEmpty removes nodes that run nothing.
	WhenEmpty ConsolidationPolicy = "WhenEmpty"
	// WhenEmptyOrUnderutilized also removes nodes whose pods all have room on other nodes.
	WhenEmptyOrUnderutilized ConsolidationPolicy = "WhenEmptyOrUnderutilized"
)

// OutdatedPolicy is what happens to outdated VMs.
// +kubebuilder:validation:Enum=Keep;Replace
type OutdatedPolicy string

const (
	// OutdatedKeep leaves outdated VMs as they are.
	OutdatedKeep OutdatedPolicy = "Keep"
	// OutdatedReplace replaces them.
	OutdatedReplace OutdatedPolicy = "Replace"
)

// DisruptionReason is why the operator removes a VM by itself.
// +kubebuilder:validation:Enum=Empty;Underutilized;Outdated
type DisruptionReason string

const (
	// DisruptionEmpty is the removal of nodes that run nothing.
	DisruptionEmpty DisruptionReason = "Empty"
	// DisruptionUnderutilized is the removal of nodes whose pods have room on other nodes.
	DisruptionUnderutilized DisruptionReason = "Underutilized"
	// DisruptionOutdated is the replacement of outdated VMs.
	DisruptionOutdated DisruptionReason = "Outdated"
)

// DisruptionBudget limits how many VMs may be on their way out at the same time.
// +kubebuilder:validation:XValidation:rule="has(self.schedule) == has(self.duration)",message="schedule and duration go together"
// +kubebuilder:validation:XValidation:rule="!has(self.timeZone) || has(self.schedule)",message="timeZone needs a schedule"
type DisruptionBudget struct {
	// Nodes is how many VMs may go at the same time: a number, or a percentage of the
	// pool's VMs, rounded up. `0` keeps them all.
	// +kubebuilder:validation:Pattern=`^([0-9]{1,5}|[0-9]{1,2}%|100%)$`
	Nodes string `json:"nodes"`

	// Schedule is when the budget begins to hold, as in a CronJob: `0 8 * * mon-fri`, or
	// `@daily`. Without it, the budget always holds.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=100
	// +kubebuilder:validation:XValidation:rule="!self.contains('TZ') && !self.contains('@every')",message="use timeZone for the time zone, and a time instead of @every"
	// +optional
	Schedule string `json:"schedule,omitempty"`

	// Duration is how long the budget holds from then on, in hours and minutes: `10h`, `1h30m`.
	// +kubebuilder:validation:Pattern=`^([0-9]{1,4}h)?([0-9]{1,5}m)?$`
	// +kubebuilder:validation:MinLength=2
	// +optional
	Duration string `json:"duration,omitempty"`

	// TimeZone of the schedule, for example `Europe/Madrid`. Default: UTC.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +optional
	TimeZone string `json:"timeZone,omitempty"`

	// Reasons the budget is about. Default: all.
	// +listType=set
	// +kubebuilder:validation:MaxItems=5
	// +optional
	Reasons []DisruptionReason `json:"reasons,omitempty"`
}

// OutdatedReason is what a VM was built from that has changed since, or why else it is to be
// replaced.
// +kubebuilder:validation:Enum=Configuration;Template;Versions;Requested;Maintenance
type OutdatedReason string

const (
	// OutdatedConfiguration means the VMNodePool's `vm` or the CloudInitConfig changed.
	OutdatedConfiguration OutdatedReason = "Configuration"
	// OutdatedTemplate means new VMs are cloned from another template.
	OutdatedTemplate OutdatedReason = "Template"
	// OutdatedVersions means the Kubernetes node has other versions than the HostConfig's
	// `kubeadmJoin.versions`.
	OutdatedVersions OutdatedReason = "Versions"
	// OutdatedRequested means the VMNodePool's annotation `pvekit.dev/replace` names the VM.
	OutdatedRequested OutdatedReason = "Requested"
	// OutdatedMaintenance means the VMNodePool's annotation `pvekit.dev/proxmox-maintenance`
	// names the VM's Proxmox node.
	OutdatedMaintenance OutdatedReason = "Maintenance"
)

// PoolNodeVersions are the versions new Kubernetes nodes of a pool get.
type PoolNodeVersions struct {
	// Kubernetes is the version of kubeadm and kubelet.
	// +optional
	Kubernetes string `json:"kubernetes,omitempty"`

	// Containerd is the version of containerd.
	// +optional
	Containerd string `json:"containerd,omitempty"`

	// Since is when the operator first saw these. Only VMs that are older can be outdated
	// because of them.
	Since metav1.Time `json:"since"`
}

// VMPhase is where a VM is in its life.
// +kubebuilder:validation:Enum=Creating;Starting;Joining;Ready;Deleting;Failed
type VMPhase string

const (
	// VMPhaseCreating means the VM is being cloned and configured.
	VMPhaseCreating VMPhase = "Creating"
	// VMPhaseStarting means the VM has been started and is booting, until its QEMU
	// guest agent reports an address.
	VMPhaseStarting VMPhase = "Starting"
	// VMPhaseJoining means the VM is running and joining Kubernetes.
	VMPhaseJoining VMPhase = "Joining"
	// VMPhaseReady means the VM is running, its QEMU guest agent reports an address
	// and, when it joins Kubernetes, its node is Ready.
	VMPhaseReady VMPhase = "Ready"
	// VMPhaseDeleting means the VM is being drained and deleted.
	VMPhaseDeleting VMPhase = "Deleting"
	// VMPhaseFailed means the VM could not be created or started; see its message.
	VMPhaseFailed VMPhase = "Failed"
)

// VMStatus is the observed state of one VM in a pool.
type VMStatus struct {
	// Name of the VM in Proxmox. It is also the hostname and, when the VM joins
	// Kubernetes, the node name.
	Name string `json:"name"`

	// InitialName is the name the VM was created with, when it got another one at its first
	// boot, see VMNameTemplate. Its cloud-init ISO is named after it.
	// +optional
	InitialName string `json:"initialName,omitempty"`

	// VMID of the VM in Proxmox.
	VMID int32 `json:"vmid"`

	// Node is the Proxmox node the VM runs on.
	Node string `json:"node"`

	// Cores is how many CPU cores the VM has in Proxmox, once it is configured. VMs keep their
	// size when the pool gets another one.
	// +optional
	Cores int32 `json:"cores,omitempty"`

	// Memory is how much memory the VM has in Proxmox, once it is configured.
	// +optional
	Memory *resource.Quantity `json:"memory,omitempty"`

	// Phase is where the VM is in its life.
	Phase VMPhase `json:"phase"`

	// Addresses are the IP addresses of the VM's first network interface, as its
	// QEMU guest agent reports them: IPv4 first, without loopback and link-local
	// addresses.
	// +optional
	Addresses []string `json:"addresses,omitempty"`

	// AssignedAddress is the static address that the operator chose for the VM, from the range in
	// its CloudInitConfig. It's free again when the VM is gone.
	// +optional
	AssignedAddress string `json:"assignedAddress,omitempty"`

	// ExtraAddresses are the static addresses that the operator chose for the interfaces in
	// ExtraNetworks of the CloudInitConfig, in the same order.
	// +listType=atomic
	// +optional
	ExtraAddresses []string `json:"extraAddresses,omitempty"`

	// PCIDevices are the PCI resource mappings that the VM has a device of, one entry per device.
	// +listType=atomic
	// +optional
	PCIDevices []string `json:"pciDevices,omitempty"`

	// TakenAddress is an address that the VM got although the cluster already used it. The VM is
	// kept off, and replaced later.
	// +optional
	TakenAddress string `json:"takenAddress,omitempty"`

	// HostKeys are the VM's public SSH host keys, as its QEMU guest agent reports them.
	// HostConfigs only accept these.
	// +optional
	// +listType=atomic
	HostKeys []string `json:"hostKeys,omitempty"`

	// HostKeysMessage says why the VM's SSH host keys can't be known. HostConfigs then
	// accept any key from it.
	// +optional
	HostKeysMessage string `json:"hostKeysMessage,omitempty"`

	// CreatedAt is when the operator created the VM.
	// +optional
	CreatedAt *metav1.Time `json:"createdAt,omitempty"`

	// StartedAt is when the operator last started the VM.
	// +optional
	StartedAt *metav1.Time `json:"startedAt,omitempty"`

	// DrainStartedAt is when the operator began to drain the VM's Kubernetes node.
	// +optional
	DrainStartedAt *metav1.Time `json:"drainStartedAt,omitempty"`

	// EmptySince is since when the VM's Kubernetes node has run nothing but DaemonSet pods,
	// in pools whose empty nodes are removed.
	// +optional
	EmptySince *metav1.Time `json:"emptySince,omitempty"`

	// UnderusedSince is since when all pods on the VM's Kubernetes node have had room on other
	// nodes, in pools whose underused nodes are removed.
	// +optional
	UnderusedSince *metav1.Time `json:"underusedSince,omitempty"`

	// LostSince is since when the VM's Proxmox node has been offline and its Kubernetes node not
	// Ready, in pools with Failover.
	// +optional
	LostSince *metav1.Time `json:"lostSince,omitempty"`

	// UnhealthySince is since when the VM has been unhealthy, in pools with Repair.
	// +optional
	UnhealthySince *metav1.Time `json:"unhealthySince,omitempty"`

	// RestartedAt is when the operator last restarted the VM because it was unhealthy. It is
	// forgotten when the VM has been well an hour later.
	// +optional
	RestartedAt *metav1.Time `json:"restartedAt,omitempty"`

	// Outdated is what has changed since the VM was built. A new VM would be another one: its
	// `Configuration` or its `Template` differs. Disruption.Outdated says what happens to it.
	// A VM that is `Requested` is replaced in any case.
	// +listType=set
	// +optional
	Outdated []OutdatedReason `json:"outdated,omitempty"`

	// Message explains the phase, for example why the VM failed.
	// +optional
	Message string `json:"message,omitempty"`
}

// PoolResources are the resources a pool's VMs have in total.
type PoolResources struct {
	// Cores is the total number of CPU cores.
	Cores int32 `json:"cores"`

	// Memory is the total memory.
	Memory resource.Quantity `json:"memory"`
}

// NodeOffer is what nodes of one VM size offer to pods.
type NodeOffer struct {
	// Cores, Memory and DiskSize are the VM size it is about, as in the spec.
	Cores int32 `json:"cores"`
	// Memory of the VM.
	Memory resource.Quantity `json:"memory"`
	// DiskSize of the VM.
	// +optional
	DiskSize *resource.Quantity `json:"diskSize,omitempty"`
	// Allocatable is the least that a node of this size offered.
	Allocatable corev1.ResourceList `json:"allocatable"`
}

// CreateFailures says that VMs of a pool couldn't be created.
type CreateFailures struct {
	// Count is how many times in a row it failed. VMs created together count once.
	Count int32 `json:"count"`

	// LastTime is when it last failed.
	LastTime metav1.Time `json:"lastTime"`

	// AvoidUntil is until when pending pods go to other pools, if one fits. It is set after
	// three failures.
	// +optional
	AvoidUntil *metav1.Time `json:"avoidUntil,omitempty"`

	// Message is the last error.
	// +optional
	Message string `json:"message,omitempty"`
}

// VMNodePoolStatus is the observed state of a VMNodePool.
type VMNodePoolStatus struct {
	// Replicas is the number of VMs in the pool, in any phase.
	// +optional
	Replicas int32 `json:"replicas"`

	// ReadyReplicas is the number of VMs in the Ready phase.
	// +optional
	ReadyReplicas int32 `json:"readyReplicas"`

	// OutdatedVMs is the number of VMs that were built from an older configuration or template.
	// +optional
	OutdatedVMs int32 `json:"outdatedVMs,omitempty"`

	// NodeVersions are the versions that new Kubernetes nodes of the pool get, when the
	// HostConfig sets them.
	// +optional
	NodeVersions *PoolNodeVersions `json:"nodeVersions,omitempty"`

	// ExtraVMs is 1 while the pool has, or gets, one VM more to replace an outdated one.
	// +optional
	ExtraVMs int32 `json:"extraVMs,omitempty"`

	// EmptiedProxmoxNodes is the value of the annotation `pvekit.dev/proxmox-maintenance` once
	// the pool has no VM on the Proxmox nodes it names.
	// +optional
	EmptiedProxmoxNodes string `json:"emptiedProxmoxNodes,omitempty"`

	// DesiredReplicas is the number of VMs the pool should have with Scaling: Replicas, or
	// more when pending pods needed them.
	// +optional
	DesiredReplicas int32 `json:"desiredReplicas,omitempty"`

	// PlannedVMs are the VMs to create for pending pods, when Scaling has Sizes.
	// +listType=atomic
	// +optional
	PlannedVMs []PlannedVMs `json:"plannedVMs,omitempty"`

	// Resources are the resources the pool's VMs have in total; Limits are checked
	// against them.
	// +optional
	Resources *PoolResources `json:"resources,omitempty"`

	// NodeOffer is what the pool's Kubernetes nodes have offered to pods. With Scaling, it tells
	// what a new VM will offer, also while the pool has none.
	// +optional
	NodeOffer *NodeOffer `json:"nodeOffer,omitempty"`

	// SizeOffers are the same for the VMs of Scaling's Sizes.
	// +listType=atomic
	// +optional
	SizeOffers []NodeOffer `json:"sizeOffers,omitempty"`

	// CreateFailures exists with Scaling, from a VM that couldn't be created until one is
	// Ready or the spec changes.
	// +optional
	CreateFailures *CreateFailures `json:"createFailures,omitempty"`

	// VMs are the pool's VMs.
	// +listType=map
	// +listMapKey=name
	// +optional
	VMs []VMStatus `json:"vms,omitempty"`

	// Conditions describe the pool's state. `Ready` is true when every VM is Ready
	// and the pool has all the VMs it should have. `ScalingForPendingPods` says what
	// Scaling does, `OutOfRoom` that no Proxmox node can take another VM,
	// `ReplacingOutdated` how far the replacement of outdated VMs is, and `RepairingVMs`
	// what is done about unhealthy ones.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ObservedGeneration is the generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// VMNodePool is a pool of identical Proxmox VMs built from a CloudInitConfig. The
// operator keeps Replicas VMs and, when the VMs join Kubernetes, adds and removes VMs
// for pending pods within Limits.
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.replicas
// +kubebuilder:validation:XValidation:rule="self.metadata.name.size() <= 57 && self.metadata.name.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?$')",message="the name must be a DNS label of at most 57 characters: VM names add a 6-character suffix and are used as hostnames"
// +kubebuilder:resource:scope=Cluster,shortName=vmnp,categories=pvekit
// +kubebuilder:printcolumn:name="Config",type=string,JSONPath=`.spec.cloudInitConfigRef.name`
// +kubebuilder:printcolumn:name="Replicas",type=integer,JSONPath=`.spec.replicas`
// +kubebuilder:printcolumn:name="VMs",type=integer,JSONPath=`.status.replicas`
// +kubebuilder:printcolumn:name="Ready",type=integer,JSONPath=`.status.readyReplicas`
// +kubebuilder:printcolumn:name="Outdated",type=integer,JSONPath=`.status.outdatedVMs`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type VMNodePool struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   VMNodePoolSpec   `json:"spec,omitempty"`
	Status VMNodePoolStatus `json:"status,omitempty"`
}

// VMNodePoolList is a list of VMNodePools.
// +kubebuilder:object:root=true
type VMNodePoolList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VMNodePool `json:"items"`
}
