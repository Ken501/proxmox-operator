package v1alpha1

// Condition types.
const (
	// ConditionReady is true when the object is fully usable: a CloudInitConfig's
	// templates and storages exist, a VMNodePool's VMs are all
	// Ready, or a HostConfig's hosts are all configured.
	ConditionReady = "Ready"

	// ConditionCloudInitConfigReady is true when a VMNodePool's CloudInitConfig exists
	// and is Ready.
	ConditionCloudInitConfigReady = "CloudInitConfigReady"

	// ConditionScaling is true when a VMNodePool can add VMs for pending pods. It only
	// exists with spec.scaling.pendingPods.
	ConditionScaling = "ScalingForPendingPods"

	// ConditionOutOfRoom is true while no Proxmox node can take another VM of a VMNodePool
	// that scales for pending pods. It only exists then. Pods that need a new VM go to
	// other pools once it has been true for a minute.
	ConditionOutOfRoom = "OutOfRoom"

	// ConditionReplacing is set on VMNodePools whose outdated VMs are replaced: True while the
	// operator is at it, and otherwise the message says what it waits for.
	ConditionReplacing = "ReplacingOutdated"

	// ConditionRepairing is set on VMNodePools whose unhealthy VMs are repaired: True while the
	// operator restarts or replaces one, and otherwise the message says what it waits for.
	ConditionRepairing = "RepairingVMs"

	// ConditionFailover is set on VMNodePools that replace the VMs of an offline Proxmox node: True
	// while it does or the old VMs still wait for their node, and otherwise the message says why not.
	ConditionFailover = "FailingOver"

	// ConditionEmptying is set on VMNodePools with MaintenanceAnnotation: True while the pool has
	// VMs on the Proxmox nodes it names.
	ConditionEmptying = "EmptyingProxmoxNodes"
)

// Condition reasons.
const (
	ReasonReady                   = "Ready"
	ReasonPaused                  = "Paused"
	ReasonTemplateNotFound        = "TemplateNotFound"
	ReasonTemplateNotUsable       = "TemplateNotUsable"
	ReasonStorageNotFound         = "StorageNotFound"
	ReasonStorageContentMissing   = "StorageContentMissing"
	ReasonInvalidUserData         = "InvalidUserData"
	ReasonProxmoxError            = "ProxmoxError"
	ReasonCloudInitConfigNotFound = "CloudInitConfigNotFound"
	ReasonCloudInitConfigNotReady = "CloudInitConfigNotReady"
	ReasonInvalidSpec             = "InvalidSpec"
	ReasonNodeNotFound            = "NodeNotFound"
	ReasonProvisioning            = "Provisioning"
	ReasonLimitReached            = "LimitReached"
	ReasonProxmoxNodeOffline      = "ProxmoxNodeOffline"
	ReasonVMFailed                = "VMFailed"
	ReasonDeleting                = "Deleting"
	ReasonVMNodePoolNotFound      = "VMNodePoolNotFound"
	ReasonSecretNotFound          = "SecretNotFound"
	ReasonSecretNotAllowed        = "SecretNotAllowed"
	ReasonConfigMapNotFound       = "ConfigMapNotFound"
	ReasonImageNotAllowed         = "ImageNotAllowed"
	ReasonJoinNotPossible         = "JoinNotPossible"
	ReasonWaitingForHosts         = "WaitingForHosts"
	ReasonRunning                 = "Running"
	ReasonRunError                = "RunError"
	ReasonHostFailed              = "HostFailed"
	ReasonRollingOut              = "RollingOut"
	ReasonNodesNotReady           = "NodesNotReady"
	ReasonActive                  = "Active"
	ReasonNotAllowed              = "NotAllowed"
	ReasonNotJoined               = "NotJoined"
	ReasonReadError               = "ReadError"
	ReasonNoRoom                  = "NoRoom"
	ReasonPodsElsewhere           = "PodsElsewhere"
	ReasonVMsFail                 = "VMsFail"
	ReasonBuilding                = "Building"
	ReasonBuildFailed             = "BuildFailed"
	ReasonInUse                   = "InUse"
	ReasonNameTaken               = "NameTaken"
	ReasonReplacing               = "Replacing"
	ReasonWaiting                 = "Waiting"
	ReasonUpToDate                = "UpToDate"
	ReasonRepairing               = "Repairing"
	ReasonHealthy                 = "Healthy"
	ReasonFailedOver              = "FailedOver"
	ReasonEmptying                = "Emptying"
	ReasonEmpty                   = "Empty"
)

// Finalizer keeps a VMNodePool until its VMs are deleted.
const Finalizer = "pvekit.dev/vms"

// TemplateFinalizer keeps a VMTemplate until its templates in Proxmox are deleted.
const TemplateFinalizer = "pvekit.dev/templates"

// RerunAnnotation on a HostConfig configures all its hosts again when its value changes.
const RerunAnnotation = "pvekit.dev/rerun"

// PausedAnnotation on any of the resources makes the operator only report on it and change
// nothing, until the annotation is removed or "false".
const PausedAnnotation = "pvekit.dev/paused"

// DoNotDisruptAnnotation on a Kubernetes node, or on a pod on it, makes the operator remove
// other nodes first when it chooses which ones go.
const DoNotDisruptAnnotation = "pvekit.dev/do-not-disrupt"

// ConsolidationDryRunAnnotation on a VMNodePool makes the operator only say which underused
// nodes it would empty.
const ConsolidationDryRunAnnotation = "pvekit.dev/consolidation-dry-run"

// ReplaceAnnotation on a VMNodePool makes the operator replace the VMs that it names, separated
// by commas. The operator removes each name once the VM is being deleted.
const ReplaceAnnotation = "pvekit.dev/replace"

// MaintenanceAnnotation on a VMNodePool names Proxmox nodes, separated by commas, that get no new
// VMs of the pool. Those they have are replaced by VMs on other nodes.
const MaintenanceAnnotation = "pvekit.dev/proxmox-maintenance"

// Annotations on the Kubernetes nodes of a VMNodePool's VMs: what the VM was built from.
const (
	// ConfigHashAnnotation is a hash of the configuration the VM was created with.
	ConfigHashAnnotation = "pvekit.dev/config-hash"
	// CreatedByAnnotation is the version of the operator that created the VM.
	CreatedByAnnotation = "pvekit.dev/created-by"
	// TemplateAnnotation is the name and VMID of the template the VM was cloned from.
	TemplateAnnotation = "pvekit.dev/template"
)
