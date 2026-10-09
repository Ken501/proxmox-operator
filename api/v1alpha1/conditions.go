package v1alpha1

// Condition types.
const (
	// ConditionReady is true when the object is fully usable: a CloudInitConfig's
	// templates and storages exist, or a VMClaim's VMs are all Ready.
	ConditionReady = "Ready"

	// ConditionCloudInitConfigReady is true when a VMClaim's CloudInitConfig exists
	// and is Ready.
	ConditionCloudInitConfigReady = "CloudInitConfigReady"
)

// Condition reasons.
const (
	ReasonReady                   = "Ready"
	ReasonTemplateNotFound        = "TemplateNotFound"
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
	ReasonVMFailed                = "VMFailed"
	ReasonDeleting                = "Deleting"
)

// Finalizer keeps a VMClaim until its VMs are deleted.
const Finalizer = "pvekit.dev/vms"
