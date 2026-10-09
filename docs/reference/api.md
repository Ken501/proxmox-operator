# API Reference

## Packages
- [pvekit.dev/v1alpha1](#pvekitdevv1alpha1)


## pvekit.dev/v1alpha1

Package v1alpha1 contains the v1alpha1 API of the pvekit.dev group: VMNodePool and
CloudInitConfig.

### Resource Types
- [CloudInitConfig](#cloudinitconfig)
- [VMNodePool](#vmnodepool)



#### CloudInitConfig



CloudInitConfig describes how VMs are built: the template they are cloned from,
their storage and network, and their cloud-init. It is to a VMNodePool what a NodeClass
is to a NodePool in Karpenter.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `pvekit.dev/v1alpha1` | | |
| `kind` _string_ | `CloudInitConfig` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[CloudInitConfigSpec](#cloudinitconfigspec)_ |  |  |  |
| `status` _[CloudInitConfigStatus](#cloudinitconfigstatus)_ |  |  |  |


#### CloudInitConfigReference



CloudInitConfigReference names a CloudInitConfig.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the CloudInitConfig. |  | MinLength: 1 <br /> |


#### CloudInitConfigSpec



CloudInitConfigSpec describes how the VMs of a VMNodePool are built: the template they
are cloned from, where their disks and cloud-init data go, their network, and what
cloud-init does on first boot.



_Appears in:_
- [CloudInitConfig](#cloudinitconfig)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `template` _[TemplateSelector](#templateselector)_ | Template selects the Proxmox VM template the VMs are cloned from. The template<br />must have cloud-init installed; its own cloud-init drive is replaced by the<br />operator's ISO. |  |  |
| `storage` _string_ | Storage is the Proxmox storage the cloned disks are written to. It must allow<br />the `images` content type and be available on every node VMs are placed on. |  | MinLength: 1 <br /> |
| `isoStorage` _string_ | ISOStorage is the Proxmox storage the operator uploads each VM's cloud-init ISO<br />to, on the VM's node. It must allow the `iso` content type. Each ISO is a few<br />kilobytes and is deleted with its VM, so a small, dedicated storage is enough. |  | MinLength: 1 <br /> |
| `network` _[NetworkSpec](#networkspec)_ | Network configures the VM's first network interface, net0, which replaces the<br />template's (with a new MAC address). The interface gets its address from DHCP. | \{  \} | Optional: \{\} <br /> |
| `user` _string_ | User is the name of the default user cloud-init creates. When unset, the<br />image's default user is kept (for example `ubuntu` on Ubuntu cloud images). |  | MaxLength: 32 <br />Pattern: `^[a-z_][a-z0-9_-]*$` <br />Optional: \{\} <br /> |
| `sshAuthorizedKeys` _string array_ | SSHAuthorizedKeys are public keys added to the default user. |  | Optional: \{\} <br /> |
| `userData` _string_ | UserData is a cloud-config document (it must start with `#cloud-config`) that<br />cloud-init runs on first boot. The operator adds the hostname, the user, the<br />SSH keys and, when Kubernetes is set, the steps that join the cluster. Its own<br />commands run after the ones in this document. |  | Optional: \{\} <br /> |
| `installGuestAgent` _boolean_ | InstallGuestAgent makes cloud-init install and start the QEMU guest agent<br />(package qemu-guest-agent) on first boot. The operator reads each VM's<br />addresses from the agent and counts a VM as Ready only once the agent reports<br />one. Set it to false when the template's image already runs the agent. | true | Optional: \{\} <br /> |
| `kubernetes` _[KubernetesJoin](#kubernetesjoin)_ | Kubernetes, when set, makes every VM join this Kubernetes cluster as a node<br />with `kubeadm join`. The image or UserData must install a container runtime,<br />kubeadm and kubelet. VMNodePools that use this config then also add VMs for pods<br />that can't be scheduled. |  | Optional: \{\} <br /> |
| `tags` _string array_ | Tags are added to every VM in Proxmox, next to the operator's own tags. |  | items:Pattern: `^[a-z0-9_][a-z0-9_.+-]*$` <br />Optional: \{\} <br /> |


#### CloudInitConfigStatus



CloudInitConfigStatus is the observed state of a CloudInitConfig.



_Appears in:_
- [CloudInitConfig](#cloudinitconfig)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `templates` _[TemplateRef](#templateref) array_ | Templates are the Proxmox templates that match spec.template, one per node. |  | Optional: \{\} <br /> |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#condition-v1-meta) array_ | Conditions describe the config's state. `Ready` is true when the templates<br />and storages exist and the operator can use them. |  | Optional: \{\} <br /> |
| `observedGeneration` _integer_ | ObservedGeneration is the generation the status was computed for. |  | Optional: \{\} <br /> |


#### Disruption



Disruption controls when the operator removes VMs it added for pending pods.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `consolidateAfter` _string_ | ConsolidateAfter is how long a node must run nothing but DaemonSet pods before<br />the operator drains it and deletes its VM. The pool never shrinks below<br />Replicas. `Never` turns scale-down off. | 5m | Pattern: `^(([0-9]+(s\|m\|h))+\|Never)$` <br />Optional: \{\} <br /> |


#### KubernetesJoin



KubernetesJoin configures how VMs join the cluster the operator runs in.



_Appears in:_
- [CloudInitConfigSpec](#cloudinitconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiServerEndpoint` _string_ | APIServerEndpoint is the `host:port` of the Kubernetes API server the VMs join.<br />When unset, the operator reads it from the `cluster-info` ConfigMap in the<br />`kube-public` namespace, which kubeadm creates. |  | Pattern: `^[^:/\s]+:[0-9]\{1,5\}$` <br />Optional: \{\} <br /> |
| `tokenTTL` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#duration-v1-meta)_ | TokenTTL is how long each VM's bootstrap token stays valid. The VM must join<br />within this time; the operator deletes the token as soon as the node joins. | 1h | Optional: \{\} <br /> |


#### KubernetesNode



KubernetesNode sets the labels and taints of the nodes VMs register as.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `labels` _object (keys:string, values:string)_ | Labels are added to every node. |  | Optional: \{\} <br /> |
| `taints` _[Taint](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#taint-v1-core) array_ | Taints are added to every node. |  | Optional: \{\} <br /> |


#### Limits



Limits cap the total size of a pool. Unset fields have no limit.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `maxVMs` _integer_ | MaxVMs is the most VMs the pool may have. |  | Minimum: 0 <br />Optional: \{\} <br /> |
| `cores` _integer_ | Cores is the most CPU cores the pool's VMs may have in total. |  | Minimum: 0 <br />Optional: \{\} <br /> |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory is the most memory the pool's VMs may have in total. |  | Optional: \{\} <br /> |


#### NetworkSpec



NetworkSpec configures a VM network interface.



_Appears in:_
- [CloudInitConfigSpec](#cloudinitconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `bridge` _string_ | Bridge is the Proxmox bridge the interface is attached to. | vmbr0 | Pattern: `^[a-zA-Z][a-zA-Z0-9_.-]*$` <br />Optional: \{\} <br /> |
| `vlan` _integer_ | VLAN is the VLAN tag of the interface. Unset means untagged. |  | Maximum: 4094 <br />Minimum: 1 <br />Optional: \{\} <br /> |
| `model` _string_ | Model is the emulated network card. | virtio | Enum: [virtio e1000 e1000e rtl8139 vmxnet3] <br />Optional: \{\} <br /> |


#### Placement



Placement chooses the Proxmox nodes VMs run on.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `nodes` _string array_ | Nodes are the Proxmox nodes VMs may run on. When empty, any node the operator<br />can see may be used. The operator spreads a pool's VMs across these nodes,<br />preferring the node with the most free memory. |  | Optional: \{\} <br /> |


#### PoolResources



PoolResources are the resources a pool's VMs have in total.



_Appears in:_
- [VMNodePoolStatus](#vmnodepoolstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cores` _integer_ | Cores is the total number of CPU cores. |  |  |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory is the total memory. |  |  |


#### TemplateRef



TemplateRef is a Proxmox template on a node.



_Appears in:_
- [CloudInitConfigStatus](#cloudinitconfigstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `node` _string_ | Node is the Proxmox node the template is on. |  |  |
| `vmid` _integer_ | VMID of the template. |  |  |


#### TemplateSelector



TemplateSelector selects a Proxmox VM template by name or by VMID.



_Appears in:_
- [CloudInitConfigSpec](#cloudinitconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the template. Several templates may share a name, for example one per<br />Proxmox node; the operator then clones the one on the VM's node, and otherwise<br />any of them. |  | MinLength: 1 <br />Optional: \{\} <br /> |
| `vmid` _integer_ | VMID of the template. |  | Minimum: 100 <br />Optional: \{\} <br /> |


#### VMNodePool



VMNodePool is a pool of identical Proxmox VMs built from a CloudInitConfig. The
operator keeps Replicas VMs and, when the VMs join Kubernetes, adds and removes VMs
for pending pods within Limits. It is the operator's counterpart to Karpenter's
NodePool.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `pvekit.dev/v1alpha1` | | |
| `kind` _string_ | `VMNodePool` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[VMNodePoolSpec](#vmnodepoolspec)_ |  |  |  |
| `status` _[VMNodePoolStatus](#vmnodepoolstatus)_ |  |  |  |


#### VMNodePoolSpec



VMNodePoolSpec describes a pool of identical Proxmox VMs.



_Appears in:_
- [VMNodePool](#vmnodepool)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cloudInitConfigRef` _[CloudInitConfigReference](#cloudinitconfigreference)_ | CloudInitConfigRef names the CloudInitConfig the VMs are built from. |  |  |
| `replicas` _integer_ | Replicas is the number of VMs the operator always keeps. When the<br />CloudInitConfig joins VMs to Kubernetes, the operator adds VMs above this<br />number for pods that can't be scheduled, up to Limits, and removes them again<br />once they are empty. Otherwise the pool has exactly this many VMs. | 0 | Minimum: 0 <br />Optional: \{\} <br /> |
| `limits` _[Limits](#limits)_ | Limits cap the pool's total size. The operator never creates a VM that would<br />take the pool over any of them. |  | Optional: \{\} <br /> |
| `vm` _[VMSpec](#vmspec)_ | VM is the size of every VM in the pool. |  |  |
| `placement` _[Placement](#placement)_ | Placement chooses the Proxmox nodes the VMs run on. |  | Optional: \{\} <br /> |
| `kubernetes` _[KubernetesNode](#kubernetesnode)_ | Kubernetes sets the labels and taints of the nodes the VMs register as. It<br />only applies when the CloudInitConfig joins VMs to Kubernetes. |  | Optional: \{\} <br /> |
| `disruption` _[Disruption](#disruption)_ | Disruption controls when the operator removes VMs it added for pending pods. | \{  \} | Optional: \{\} <br /> |


#### VMNodePoolStatus



VMNodePoolStatus is the observed state of a VMNodePool.



_Appears in:_
- [VMNodePool](#vmnodepool)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicas` _integer_ | Replicas is the number of VMs in the pool, in any phase. |  | Optional: \{\} <br /> |
| `readyReplicas` _integer_ | ReadyReplicas is the number of VMs in the Ready phase. |  | Optional: \{\} <br /> |
| `resources` _[PoolResources](#poolresources)_ | Resources are the resources the pool's VMs have in total; Limits are checked<br />against them. |  | Optional: \{\} <br /> |
| `vms` _[VMStatus](#vmstatus) array_ | VMs are the pool's VMs. |  | Optional: \{\} <br /> |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#condition-v1-meta) array_ | Conditions describe the pool's state. `Ready` is true when every VM is Ready<br />and the pool has at least Replicas VMs. |  | Optional: \{\} <br /> |
| `observedGeneration` _integer_ | ObservedGeneration is the generation the status was computed for. |  | Optional: \{\} <br /> |


#### VMPhase

_Underlying type:_ _string_

VMPhase is where a VM is in its life.

_Validation:_
- Enum: [Creating Starting Joining Ready Deleting Failed]

_Appears in:_
- [VMStatus](#vmstatus)

| Field | Description |
| --- | --- |
| `Creating` | VMPhaseCreating means the VM is being cloned and configured.<br /> |
| `Starting` | VMPhaseStarting means the VM has been started and is booting, until its QEMU<br />guest agent reports an address.<br /> |
| `Joining` | VMPhaseJoining means the VM is running and joining Kubernetes.<br /> |
| `Ready` | VMPhaseReady means the VM is running, its QEMU guest agent reports an address<br />and, when it joins Kubernetes, its node is Ready.<br /> |
| `Deleting` | VMPhaseDeleting means the VM is being drained and deleted.<br /> |
| `Failed` | VMPhaseFailed means the VM could not be created or started; see its message.<br /> |


#### VMSpec



VMSpec is the size and hardware of a VM.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cores` _integer_ | Cores is the number of CPU cores. | 2 | Maximum: 512 <br />Minimum: 1 <br />Optional: \{\} <br /> |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory is the VM's memory, a whole number of MiB (for example `4Gi` or<br />`3072Mi`). |  |  |
| `diskSize` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | DiskSize grows the template's boot disk to this size. Disks are never shrunk;<br />when unset or smaller than the template's disk, the disk keeps its size. |  | Optional: \{\} <br /> |
| `cpuType` _string_ | CPUType is the Proxmox CPU type, for example `host` or `x86-64-v2-AES`. When<br />unset, the template's CPU type is kept. |  | MinLength: 1 <br />Optional: \{\} <br /> |
| `startOnBoot` _boolean_ | StartOnBoot starts the VM when its Proxmox node boots. | true | Optional: \{\} <br /> |


#### VMStatus



VMStatus is the observed state of one VM in a pool.



_Appears in:_
- [VMNodePoolStatus](#vmnodepoolstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the VM in Proxmox. It is also the hostname and, when the VM joins<br />Kubernetes, the node name. |  |  |
| `vmid` _integer_ | VMID of the VM in Proxmox. |  |  |
| `node` _string_ | Node is the Proxmox node the VM runs on. |  |  |
| `phase` _[VMPhase](#vmphase)_ | Phase is where the VM is in its life. |  | Enum: [Creating Starting Joining Ready Deleting Failed] <br /> |
| `addresses` _string array_ | Addresses are the IP addresses of the VM's first network interface, as its<br />QEMU guest agent reports them: IPv4 first, without loopback and link-local<br />addresses. |  | Optional: \{\} <br /> |
| `nodeName` _string_ | NodeName is the name of the Kubernetes node the VM registered as. |  | Optional: \{\} <br /> |
| `createdAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | CreatedAt is when the operator created the VM. |  | Optional: \{\} <br /> |
| `message` _string_ | Message explains the phase, for example why the VM failed. |  | Optional: \{\} <br /> |


