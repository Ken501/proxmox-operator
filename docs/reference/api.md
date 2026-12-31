# API Reference

## Packages
- [pvekit.dev/v1alpha1](#pvekitdevv1alpha1)


## pvekit.dev/v1alpha1

Package v1alpha1 contains the v1alpha1 API of the pvekit.dev group: VMNodePool,
CloudInitConfig and HostConfig.

### Resource Types
- [CloudInitConfig](#cloudinitconfig)
- [HostConfig](#hostconfig)
- [VMNodePool](#vmnodepool)
- [VMTemplate](#vmtemplate)



#### BuiltTemplate



BuiltTemplate is a template that the operator builds, or has built, on a node.



_Appears in:_
- [VMTemplateStatus](#vmtemplatestatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `node` _string_ | Node is the Proxmox node. |  |  |
| `vmid` _integer_ | VMID of the template, once it has one. |  | Optional: \{\} <br /> |
| `checksum` _string_ | Checksum of the image it's built from. |  |  |
| `preparation` _string_ | Preparation identifies the `prepare` it's built with, when there is one. |  | Optional: \{\} <br /> |
| `phase` _[TemplatePhase](#templatephase)_ | Phase says how far it is. |  | Enum: [Downloading Importing Preparing Converting Ready Failed Deleting] <br /> |
| `task` _string_ | Task is the Proxmox task that is running for it. |  | Optional: \{\} <br /> |
| `message` _string_ | Message explains the phase, for example why the build failed. |  | Optional: \{\} <br /> |
| `since` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | Since is when the phase began. |  | Optional: \{\} <br /> |


#### CloneMode

_Underlying type:_ _string_

CloneMode is how a VM's disks are made from its template's.

_Validation:_
- Enum: [Full Linked]

_Appears in:_
- [CloudInitConfigSpec](#cloudinitconfigspec)

| Field | Description |
| --- | --- |
| `Full` | CloneFull copies the template's disks.<br /> |
| `Linked` | CloneLinked shares the template's data.<br /> |


#### CloudInitConfig



CloudInitConfig describes how VMs are built: the template they are cloned from,
their storage and network, and their cloud-init.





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
| `cloneMode` _[CloneMode](#clonemode)_ | CloneMode is how VMs get their disks. Full copies the template's. Linked only stores what a<br />VM changes: VMs are created at once, but need the template for as long as they exist, and<br />Storage must be the one that the template is on. | Full | Enum: [Full Linked] <br />Optional: \{\} <br /> |
| `isoStorage` _string_ | ISOStorage is the Proxmox storage the operator uploads each VM's cloud-init ISO<br />to, on the VM's node. It must allow the `iso` content type. Each ISO is a few<br />kilobytes and is deleted with its VM, so a small, dedicated storage is enough. |  | MinLength: 1 <br /> |
| `network` _[VMNetworkSpec](#vmnetworkspec)_ | Network configures the VM's first network interface, net0, which replaces the<br />template's (with a new MAC address). The interface gets its address from DHCP, or<br />from a range, see IPv4. | \{  \} | Optional: \{\} <br /> |
| `extraNetworks` _[ExtraNetworkSpec](#extranetworkspec) array_ | ExtraNetworks are more network interfaces, net1 and on, for example for storage. The<br />default route, the VM's address in the status and its Kubernetes node's stay those of<br />Network. |  | MaxItems: 7 <br />Optional: \{\} <br /> |
| `firewall` _[Firewall](#firewall)_ | Firewall filters the traffic of the VMs in Proxmox, on all their interfaces. It only<br />works while the firewall is on for the whole Proxmox cluster. |  | Optional: \{\} <br /> |
| `user` _string_ | User is the name of the default user cloud-init creates. When unset, the<br />image's default user is kept (for example `ubuntu` on Ubuntu cloud images). |  | MaxLength: 32 <br />Pattern: `^[a-z_][a-z0-9_-]*$` <br />Optional: \{\} <br /> |
| `sshAuthorizedKeys` _string array_ | SSHAuthorizedKeys are public keys added to the default user. |  | Optional: \{\} <br /> |
| `userData` _string_ | UserData is a cloud-config document (it must start with `#cloud-config`) that<br />cloud-init runs on first boot. The operator adds the hostname, the user, the<br />SSH keys and, when Kubernetes is set, the steps that join the cluster. Its own<br />commands run after the ones in this document. |  | Optional: \{\} <br /> |
| `installGuestAgent` _boolean_ | InstallGuestAgent makes cloud-init install and start the QEMU guest agent<br />(package qemu-guest-agent) on first boot. The operator reads each VM's<br />addresses from the agent and counts a VM as Ready only once the agent reports<br />one. Set it to false when the template's image already runs the agent. | true | Optional: \{\} <br /> |
| `kubernetes` _[KubernetesJoin](#kubernetesjoin)_ | Kubernetes, when set, makes every VM join this Kubernetes cluster as a node<br />with `kubeadm join`. The image or UserData must install a container runtime,<br />kubeadm and kubelet. Planned: it has no effect yet. Use a HostConfig to join VMs. |  | Optional: \{\} <br /> |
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


#### ConsolidationPolicy

_Underlying type:_ _string_

ConsolidationPolicy is which nodes the operator removes by itself.

_Validation:_
- Enum: [WhenEmpty WhenEmptyOrUnderutilized]

_Appears in:_
- [Disruption](#disruption)

| Field | Description |
| --- | --- |
| `WhenEmpty` | WhenEmpty removes nodes that run nothing.<br /> |
| `WhenEmptyOrUnderutilized` | WhenEmptyOrUnderutilized also removes nodes whose pods all have room on other nodes.<br /> |


#### CreateFailures



CreateFailures says that VMs of a pool couldn't be created.



_Appears in:_
- [VMNodePoolStatus](#vmnodepoolstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `count` _integer_ | Count is how many times in a row it failed. VMs created together count once. |  |  |
| `lastTime` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | LastTime is when it last failed. |  |  |
| `avoidUntil` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | AvoidUntil is until when pending pods go to other pools, if one fits. It is set after<br />three failures. |  | Optional: \{\} <br /> |
| `message` _string_ | Message is the last error. |  | Optional: \{\} <br /> |


#### Disruption



Disruption controls when the operator removes VMs that aren't needed.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `consolidationPolicy` _[ConsolidationPolicy](#consolidationpolicy)_ | ConsolidationPolicy is which nodes the operator removes: only those that run nothing, or<br />also those whose pods all have room on other nodes. It then evicts these pods, one node<br />of the pool at a time. | WhenEmpty | Enum: [WhenEmpty WhenEmptyOrUnderutilized] <br />Optional: \{\} <br /> |
| `deleteEmptyDirData` _boolean_ | DeleteEmptyDirData also lets pods with emptyDir volumes be moved off underused nodes. What<br />is in these volumes is lost then. Without it, such a pod keeps its node. |  | Optional: \{\} <br /> |
| `consolidateAfter` _string_ | ConsolidateAfter is how long a node must run nothing but DaemonSet pods before<br />the operator deletes its VM. It applies to pools with Scaling.PendingPods, which never<br />shrink below Replicas this way. `Never` turns it off. | 5m | Pattern: `^(([0-9]+(s\|m\|h))+\|Never)$` <br />Optional: \{\} <br /> |
| `outdated` _[OutdatedPolicy](#outdatedpolicy)_ | Outdated is what happens to VMs that were built from an older configuration or template:<br />`Keep` leaves them, `Replace` replaces them one at a time. For that, the pool gets one VM<br />more for a while, which Limits must allow. | Keep | Enum: [Keep Replace] <br />Optional: \{\} <br /> |
| `budgets` _[DisruptionBudget](#disruptionbudget) array_ | Budgets limit how many VMs the operator may remove at the same time, and when. Of those<br />that hold at the moment, the strictest counts. Without any, there is no limit. They don't<br />apply to what you ask for yourself, such as fewer Replicas. |  | MaxItems: 20 <br />Optional: \{\} <br /> |


#### DisruptionBudget



DisruptionBudget limits how many VMs may be on their way out at the same time.



_Appears in:_
- [Disruption](#disruption)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `nodes` _string_ | Nodes is how many VMs may go at the same time: a number, or a percentage of the<br />pool's VMs, rounded up. `0` keeps them all. |  | Pattern: `^([0-9]\{1,5\}\|[0-9]\{1,2\}%\|100%)$` <br /> |
| `schedule` _string_ | Schedule is when the budget begins to hold, as in a CronJob: `0 8 * * mon-fri`, or<br />`@daily`. Without it, the budget always holds. |  | MaxLength: 100 <br />MinLength: 1 <br />Optional: \{\} <br /> |
| `duration` _string_ | Duration is how long the budget holds from then on, in hours and minutes: `10h`, `1h30m`. |  | MinLength: 2 <br />Pattern: `^([0-9]\{1,4\}h)?([0-9]\{1,5\}m)?$` <br />Optional: \{\} <br /> |
| `timeZone` _string_ | TimeZone of the schedule, for example `Europe/Madrid`. Default: UTC. |  | MaxLength: 64 <br />MinLength: 1 <br />Optional: \{\} <br /> |
| `reasons` _[DisruptionReason](#disruptionreason) array_ | Reasons the budget is about. Default: all. |  | Enum: [Empty Underutilized Outdated] <br />MaxItems: 5 <br />Optional: \{\} <br /> |


#### DisruptionReason

_Underlying type:_ _string_

DisruptionReason is why the operator removes a VM by itself.

_Validation:_
- Enum: [Empty Underutilized Outdated]

_Appears in:_
- [DisruptionBudget](#disruptionbudget)

| Field | Description |
| --- | --- |
| `Empty` | DisruptionEmpty is the removal of nodes that run nothing.<br /> |
| `Underutilized` | DisruptionUnderutilized is the removal of nodes whose pods have room on other nodes.<br /> |
| `Outdated` | DisruptionOutdated is the replacement of outdated VMs.<br /> |


#### ExtraDisk



ExtraDisk is an empty disk that each VM gets besides its boot disk.



_Appears in:_
- [VMSpec](#vmspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name is the disk's serial number, by which the VM finds it as<br />`/dev/disk/by-id/pvekit-<name>`. |  | MaxLength: 20 <br />Pattern: `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$` <br /> |
| `size` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Size is a whole number of GiB, for example `200Gi`. |  |  |
| `storage` _string_ | Storage in Proxmox. When unset, it's that of the CloudInitConfig. |  | MinLength: 1 <br />Optional: \{\} <br /> |
| `ssd` _boolean_ | SSD tells the VM that the disk is an SSD. |  | Optional: \{\} <br /> |
| `discard` _boolean_ | Discard passes on which blocks the VM doesn't need any more, so that the storage can<br />free them. | true | Optional: \{\} <br /> |


#### ExtraIPv4Spec



ExtraIPv4Spec is a range of static addresses in a network without a router for the VMs.



_Appears in:_
- [ExtraNetworkSpec](#extranetworkspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `addresses` _string array_ | Addresses are the addresses that VMs get: single ones, and ranges such as<br />`198.51.100.100-198.51.100.150`. Nothing else may use them. CloudInitConfigs may share them. |  | MaxItems: 64 <br />MinItems: 1 <br />items:Pattern: `^[0-9]+(\.[0-9]+)\{3\}(-[0-9]+(\.[0-9]+)\{3\})?$` <br /> |
| `prefix` _integer_ | Prefix is the length of the network's prefix, for example 24. |  | Maximum: 30 <br />Minimum: 8 <br /> |


#### ExtraNetworkSpec



ExtraNetworkSpec configures another network interface.



_Appears in:_
- [CloudInitConfigSpec](#cloudinitconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `bridge` _string_ | Bridge is the Proxmox bridge the interface is attached to. | vmbr0 | Pattern: `^[a-zA-Z][a-zA-Z0-9_.-]*$` <br />Optional: \{\} <br /> |
| `vlan` _integer_ | VLAN is the VLAN tag of the interface. Unset means untagged. |  | Maximum: 4094 <br />Minimum: 1 <br />Optional: \{\} <br /> |
| `model` _string_ | Model is the emulated network card. | virtio | Enum: [virtio e1000 e1000e rtl8139 vmxnet3] <br />Optional: \{\} <br /> |
| `mtu` _integer_ | MTU is the largest packet that the interface sends, for example 9000 on a storage<br />network. The bridge must allow it. Unset means 1500, or what DHCP says. |  | Maximum: 65520 <br />Minimum: 576 <br />Optional: \{\} <br /> |
| `ipv4` _[ExtraIPv4Spec](#extraipv4spec)_ | IPv4 has the static addresses of the interface. |  |  |


#### Failover



Failover says when the VMs of a Proxmox node that is offline are replaced.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `after` _string_ | After is how long a VM's Proxmox node must be offline, and its Kubernetes node not Ready, before<br />the VM is replaced. At least `1m`. | 10m | MaxLength: 20 <br />Pattern: `^([0-9]\{1,6\}(s\|m\|h))+$` <br />Optional: \{\} <br /> |
| `maxNodes` _integer_ | MaxNodes is how many Proxmox nodes with VMs of the pool may be offline for their VMs to be<br />replaced. With more, the cause is probably the network, and the operator waits. | 1 | Maximum: 1000 <br />Minimum: 1 <br />Optional: \{\} <br /> |


#### Firewall



Firewall has the rules for a VM's traffic. The first rule that fits decides.



_Appears in:_
- [CloudInitConfigSpec](#cloudinitconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `defaultIn` _[FirewallAction](#firewallaction)_ | DefaultIn is what happens to incoming traffic that no rule is about. | Drop | Enum: [Accept Drop Reject] <br />Optional: \{\} <br /> |
| `defaultOut` _[FirewallAction](#firewallaction)_ | DefaultOut is what happens to outgoing traffic that no rule is about. | Accept | Enum: [Accept Drop Reject] <br />Optional: \{\} <br /> |
| `rules` _[FirewallRule](#firewallrule) array_ | Rules in the order in which they count. |  | MaxItems: 50 <br />Optional: \{\} <br /> |


#### FirewallAction

_Underlying type:_ _string_

FirewallAction is what happens to traffic. Reject tells the sender, Drop doesn't.

_Validation:_
- Enum: [Accept Drop Reject]

_Appears in:_
- [Firewall](#firewall)
- [FirewallRule](#firewallrule)

| Field | Description |
| --- | --- |
| `Accept` | FirewallAccept lets traffic through.<br /> |
| `Drop` | FirewallDrop discards traffic.<br /> |
| `Reject` | FirewallReject discards traffic and tells the sender.<br /> |


#### FirewallDirection

_Underlying type:_ _string_

FirewallDirection is from the VM's point of view.

_Validation:_
- Enum: [In Out]

_Appears in:_
- [FirewallRule](#firewallrule)

| Field | Description |
| --- | --- |
| `In` | FirewallIn is traffic to the VM.<br /> |
| `Out` | FirewallOut is traffic from the VM.<br /> |


#### FirewallRule



FirewallRule says what happens to some traffic. Without Protocol and Peers it's about all of it.



_Appears in:_
- [Firewall](#firewall)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `direction` _[FirewallDirection](#firewalldirection)_ | Direction is In for traffic to the VM, or Out. | In | Enum: [In Out] <br />Optional: \{\} <br /> |
| `action` _[FirewallAction](#firewallaction)_ |  | Accept | Enum: [Accept Drop Reject] <br />Optional: \{\} <br /> |
| `protocol` _string_ |  |  | Enum: [tcp udp sctp icmp ipv6-icmp esp ah gre] <br />Optional: \{\} <br /> |
| `ports` _string array_ | Ports are the destination ports, each a number or a range such as `30000-32767`. |  | MaxItems: 7 <br />items:Pattern: `^[0-9]\{1,5\}(-[0-9]\{1,5\})?$` <br />Optional: \{\} <br /> |
| `peers` _string array_ | Peers are the addresses or networks at the other end, all IPv4 or all IPv6. Empty means all. |  | MaxItems: 50 <br />Optional: \{\} <br /> |
| `comment` _string_ | Comment is shown in Proxmox. |  | MaxLength: 100 <br />Pattern: `^[^\n\r]*$` <br />Optional: \{\} <br /> |


#### Host



Host is a machine to configure.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name identifies the host. It is its Ansible inventory name and, with<br />KubeadmJoin, its Kubernetes node name. |  | MaxLength: 63 <br />Pattern: `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$` <br /> |
| `address` _string_ | Address is the IP address or DNS name to connect to. |  | MaxLength: 253 <br />Pattern: `^[a-zA-Z0-9]([a-zA-Z0-9.:-]*[a-zA-Z0-9])?$` <br /> |
| `port` _integer_ | Port is the SSH port. | 22 | Maximum: 65535 <br />Minimum: 1 <br />Optional: \{\} <br /> |


#### HostConfig



HostConfig configures remote hosts over SSH with Ansible and can join them to the
cluster with kubeadm. Each run is a Job in the operator's namespace.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `pvekit.dev/v1alpha1` | | |
| `kind` _string_ | `HostConfig` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[HostConfigSpec](#hostconfigspec)_ |  |  |  |
| `status` _[HostConfigStatus](#hostconfigstatus)_ |  |  |  |


#### HostConfigRun



HostConfigRun is a run in progress.



_Appears in:_
- [HostConfigStatus](#hostconfigstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `jobName` _string_ | JobName is the Job that runs Ansible, in the operator's namespace. |  |  |
| `configHash` _string_ | ConfigHash identifies the configuration the run applies. |  |  |
| `hosts` _string array_ | Hosts are the names of the hosts the run configures. |  |  |
| `bootstrapTokenID` _string_ | BootstrapTokenID is the ID (not the secret) of the run's kubeadm bootstrap token. |  | Optional: \{\} <br /> |


#### HostConfigSpec



HostConfigSpec describes how remote hosts are configured: which hosts, how to log in
to them over SSH, and what Ansible runs on them.



_Appears in:_
- [HostConfig](#hostconfig)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `hosts` _[Host](#host) array_ | Hosts are the machines to configure. They can be any machines the cluster<br />reaches over SSH, not only VMs the operator created. |  | MaxItems: 200 <br />MinItems: 1 <br />Optional: \{\} <br /> |
| `vmNodePoolRef` _[VMNodePoolReference](#vmnodepoolreference)_ | VMNodePoolRef configures every VM of a VMNodePool, including VMs the pool adds<br />later, as soon as each one is Ready. |  | Optional: \{\} <br /> |
| `ssh` _[SSHSpec](#sshspec)_ | SSH is how to log in to the hosts. |  |  |
| `files` _[HostFile](#hostfile) array_ | Files are copied to every host before the playbooks run, for example certificates. |  | MaxItems: 100 <br />MinItems: 1 <br />Optional: \{\} <br /> |
| `playbooks` _[Playbook](#playbook) array_ | Playbooks run in order on every host. The play's `hosts` should be `all`. |  | MaxItems: 20 <br />MinItems: 1 <br />Optional: \{\} <br /> |
| `variables` _object (keys:string, values:string)_ | Variables are passed to the playbooks as extra variables. They are stored in<br />plain text: use VariablesSecretRef for secrets. |  | Optional: \{\} <br /> |
| `variablesSecretRef` _[KeyReference](#keyreference)_ | VariablesSecretRef selects a Secret key that holds a YAML or JSON document of<br />extra variables. They take precedence over Variables. |  | Optional: \{\} <br /> |
| `kubeadmJoin` _[KubeadmJoin](#kubeadmjoin)_ | KubeadmJoin, when set, joins every host to the cluster the operator runs in with<br />`kubeadm join`, after the playbooks. Each host becomes a worker node named after<br />the host. |  | Optional: \{\} <br /> |
| `k3sJoin` _[K3sJoin](#k3sjoin)_ | K3sJoin, when set, joins every host to the k3s cluster the operator runs in, as an agent,<br />after the playbooks. Each host becomes a node named after the host. |  | Optional: \{\} <br /> |
| `rke2Join` _[RKE2Join](#rke2join)_ | RKE2Join, when set, joins every host to the RKE2 cluster the operator runs in, as an agent,<br />after the playbooks. Each host becomes a node named after the host. |  | Optional: \{\} <br /> |
| `rollout` _[Rollout](#rollout)_ | Rollout, when set, brings a change to a few hosts at a time instead of to all at once. |  | Optional: \{\} <br /> |
| `job` _[JobSpec](#jobspec)_ | Job has settings of the Jobs that configure the hosts. |  | Optional: \{\} <br /> |
| `timeout` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#duration-v1-meta)_ | Timeout bounds one run, including its retries. | 30m | Optional: \{\} <br /> |


#### HostConfigStatus



HostConfigStatus is the observed state of a HostConfig.



_Appears in:_
- [HostConfig](#hostconfig)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `hosts` _[HostStatus](#hoststatus) array_ | Hosts are the hosts and their state. |  | Optional: \{\} <br /> |
| `summary` _string_ | Summary is the number of configured hosts out of all hosts, for example `2/3`. |  | Optional: \{\} <br /> |
| `runs` _integer_ | Runs counts the runs started so far; it numbers the Jobs. |  | Optional: \{\} <br /> |
| `currentRun` _[HostConfigRun](#hostconfigrun)_ | CurrentRun is the run in progress, the oldest one if there are several. |  | Optional: \{\} <br /> |
| `moreRuns` _[HostConfigRun](#hostconfigrun) array_ | MoreRuns are other runs in progress, for hosts that were new while CurrentRun was going on. |  | Optional: \{\} <br /> |
| `kubernetesVersions` _[KubernetesVersions](#kubernetesversions)_ | KubernetesVersions has the version that `versions.kubernetes: Latest` stands for. |  | Optional: \{\} <br /> |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#condition-v1-meta) array_ | Conditions describe the state. `Ready` is true when every host is configured<br />and, with KubeadmJoin, its node is Ready. |  | Optional: \{\} <br /> |
| `observedGeneration` _integer_ | ObservedGeneration is the generation the status was computed for. |  | Optional: \{\} <br /> |


#### HostFile



HostFile is a file copied to the hosts from a Secret or a ConfigMap.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `path` _string_ | Path of the file on the hosts. Missing directories are created. A file that is<br />there is replaced. |  | MaxLength: 1024 <br />Pattern: `^(/[a-zA-Z0-9@_+:.-]+)+$` <br /> |
| `secretRef` _[KeyReference](#keyreference)_ | SecretRef selects the Secret key that holds the content. A change to it configures<br />the hosts again, within the operator's resync period. |  | Optional: \{\} <br /> |
| `configMapRef` _[KeyReference](#keyreference)_ | ConfigMapRef selects the ConfigMap key that holds the content, for files that<br />aren't secret. |  | Optional: \{\} <br /> |
| `owner` _string_ | Owner of the file. | root | Pattern: `^[a-z_][a-z0-9_-]*$` <br />Optional: \{\} <br /> |
| `group` _string_ | Group of the file. | root | Pattern: `^[a-z_][a-z0-9_-]*$` <br />Optional: \{\} <br /> |
| `mode` _string_ | Mode is the file's permissions, in octal. | 0600 | Pattern: `^0[0-7]\{3\}$` <br />Optional: \{\} <br /> |


#### HostState

_Underlying type:_ _string_

HostState is where a host is in its configuration.

_Validation:_
- Enum: [Pending Running Configured Failed]

_Appears in:_
- [HostStatus](#hoststatus)

| Field | Description |
| --- | --- |
| `Pending` | HostPending means the host waits for a run.<br /> |
| `Running` | HostRunning means Ansible is running on the host.<br /> |
| `Configured` | HostConfigured means the last run succeeded with the current configuration.<br /> |
| `Failed` | HostFailed means the last run failed; it is retried later.<br /> |


#### HostStatus



HostStatus is the observed state of a host.



_Appears in:_
- [HostConfigStatus](#hostconfigstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the host. |  |  |
| `address` _string_ | Address the host was last configured at. |  |  |
| `state` _[HostState](#hoststate)_ | State is where the host is in its configuration. |  | Enum: [Pending Running Configured Failed] <br /> |
| `configHash` _string_ | ConfigHash identifies the configuration the last run applied. A Pending host has it only<br />when that run succeeded. |  | Optional: \{\} <br /> |
| `lastRunTime` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | LastRunTime is when the last run on the host finished. |  | Optional: \{\} <br /> |
| `nodeReady` _boolean_ | NodeReady is whether the host's Kubernetes node is Ready. It is only set with<br />KubeadmJoin. |  | Optional: \{\} <br /> |
| `drainStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | DrainStartedAt is since when the host's node is kept free of pods for a changed<br />configuration, with `rollout.drain`. It's unset when pods can go to the node again. |  | Optional: \{\} <br /> |
| `message` _string_ | Message explains the state. |  | Optional: \{\} <br /> |


#### IPv4Spec



IPv4Spec is a range of static addresses and what goes with them.



_Appears in:_
- [VMNetworkSpec](#vmnetworkspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `addresses` _string array_ | Addresses are the addresses that VMs get: single ones, and ranges such as<br />`192.0.2.100-192.0.2.150`. Nothing else may use them. CloudInitConfigs may share them. |  | MaxItems: 64 <br />MinItems: 1 <br />items:Pattern: `^[0-9]+(\.[0-9]+)\{3\}(-[0-9]+(\.[0-9]+)\{3\})?$` <br /> |
| `prefix` _integer_ | Prefix is the length of the network's prefix, for example 24. |  | Maximum: 30 <br />Minimum: 8 <br /> |
| `gateway` _string_ | Gateway is the address of the network's router. VMs never get it. |  | Pattern: `^[0-9]+(\.[0-9]+)\{3\}$` <br /> |
| `nameservers` _string array_ | Nameservers are the DNS servers of the VMs. Without any, VMs can't resolve names,<br />unless the image or UserData configures them. |  | MaxItems: 3 <br />items:Pattern: `^[0-9]+(\.[0-9]+)\{3\}$` <br />Optional: \{\} <br /> |


#### ImageSources



ImageSources are where containerd gets images from.



_Appears in:_
- [K3sJoin](#k3sjoin)
- [KubeadmJoin](#kubeadmjoin)
- [RKE2Join](#rke2join)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `pause` _string_ | Pause is the image of the container that keeps a pod's network, for example<br />`registry.example.com/pause:3.10.1`. The default is containerd's own, from registry.k8s.io. |  | MaxLength: 500 <br />Pattern: `^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$` <br />Optional: \{\} <br /> |
| `mirrors` _[RegistryMirror](#registrymirror) array_ | Mirrors are asked first for the images of a registry. When a mirror doesn't have an image or<br />can't be reached, containerd asks the registry itself. |  | MaxItems: 50 <br />Optional: \{\} <br /> |


#### JobSpec



JobSpec are settings of a HostConfig's Jobs.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `image` _string_ | Image replaces the Ansible image of the operator's Helm values (`hostConfigs.image`),<br />for example for more collections. The Helm value `hostConfigs.allowedImages` must allow<br />it. Another image doesn't configure hosts again. |  | MaxLength: 512 <br />Pattern: `^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$` <br />Optional: \{\} <br /> |


#### K3sJoin



K3sJoin configures how hosts join the k3s cluster the operator runs in.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `serverURL` _string_ | ServerURL is the address of a k3s server, or of what stands in front of several, for example<br />`https://k3s.example.com:6443`. The hosts must reach it. |  | MaxLength: 300 <br />Pattern: `^https://[a-zA-Z0-9.-]+(:[0-9]\{1,5\})?$` <br /> |
| `version` _string_ | Version of k3s, for example `1.36.8+k3s1`. Its minor version must be the cluster's.<br />`Cluster` is the API server's own version. When unset, hosts get that too, but nodes that<br />joined already aren't outdated when the cluster gets another one. |  | Pattern: `^(Cluster\|[0-9]\{1,3\}\.[0-9]\{1,3\}\.[0-9]\{1,3\}\+k3s[0-9]\{1,3\})$` <br />Optional: \{\} <br /> |
| `downloadURL` _string_ | DownloadURL is where hosts get k3s from: the file `v<version>/k3s` below it, and the checksums<br />`v<version>/sha256sum-amd64.txt`. The default is the project's releases on GitHub. A host that has the<br />version in /usr/local/bin/k3s already downloads nothing. |  | MaxLength: 500 <br />Pattern: `^https://[a-zA-Z0-9.-]+(:[0-9]\{1,5\})?(/[a-zA-Z0-9._~-]+)*/?$` <br />Optional: \{\} <br /> |
| `proxy` _[Proxy](#proxy)_ | Proxy is the HTTP proxy for that download and for the images. The default is the operator's.<br />Hosts always reach the server directly. |  | Optional: \{\} <br /> |
| `images` _[ImageSources](#imagesources)_ | Images is where k3s gets images from. The default is the operator's. |  | Optional: \{\} <br /> |
| `labels` _object (keys:string, values:string)_ | Labels are added to the nodes. With VMNodePoolRef, the pool's labels are added too. |  | Optional: \{\} <br /> |


#### KeyReference



KeyReference selects a key of a Secret or ConfigMap in the operator's namespace.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)
- [HostFile](#hostfile)
- [Playbook](#playbook)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the object, in the operator's namespace. |  | MinLength: 1 <br /> |
| `key` _string_ | Key in the object. |  | MinLength: 1 <br /> |


#### KubeadmJoin



KubeadmJoin configures how hosts join the cluster the operator runs in.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiServerEndpoint` _string_ | APIServerEndpoint is the `host:port` of the Kubernetes API server the hosts join.<br />When unset, it is read from the `cluster-info` ConfigMap in the `kube-public`<br />namespace, which kubeadm creates. |  | Pattern: `^[^:/\s]+:[0-9]\{1,5\}$` <br />Optional: \{\} <br /> |
| `installPackages` _boolean_ | InstallPackages prepares the host first: swap off, kernel modules and sysctls,<br />containerd, and kubeadm and kubelet of the cluster's minor version from<br />pkgs.k8s.io or KubernetesPackages. It supports Debian, Ubuntu, Rocky Linux and AlmaLinux<br />9 and 10, Fedora 44 and 45, and openSUSE Leap 16.1. Set it to false when the image or a playbook already provides them. | true | Optional: \{\} <br /> |
| `versions` _[NodeVersions](#nodeversions)_ | Versions are what InstallPackages installs. When unset, hosts get the newest patch of<br />the cluster's minor version, and the newest containerd of its package sources. Hosts that joined<br />already keep theirs. |  | Optional: \{\} <br /> |
| `kubernetesPackages` _[KubernetesPackages](#kubernetespackages)_ | KubernetesPackages is where InstallPackages gets kubeadm and kubelet from. The default<br />is the operator's, which is pkgs.k8s.io if nothing else was configured. |  | Optional: \{\} <br /> |
| `proxy` _[Proxy](#proxy)_ | Proxy is the HTTP proxy through which InstallPackages downloads packages, and<br />containerd pulls images. The default is the operator's, which is none if nothing else was<br />configured. Hosts always reach the API server directly. |  | Optional: \{\} <br /> |
| `images` _[ImageSources](#imagesources)_ | Images is where containerd gets images from, when InstallPackages installs it. The default is<br />the operator's, which is the registries in the images' names if nothing else was configured. |  | Optional: \{\} <br /> |
| `labels` _object (keys:string, values:string)_ | Labels are added to the nodes. With VMNodePoolRef, the pool's labels are added<br />too. |  | Optional: \{\} <br /> |
| `ignorePreflightErrors` _string array_ | IgnorePreflightErrors are kubeadm preflight checks whose errors become warnings. |  | Optional: \{\} <br /> |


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
| `role` _string_ | Role is the nodes' role, which `kubectl get nodes` shows: `gpu` gives them the<br />label `node-role.kubernetes.io/gpu`. Defaults to `worker`; `""` gives them none.<br />Changing it changes the role of the nodes the pool has. `control-plane` and<br />`master` aren't allowed: they attract pods meant for control plane nodes. |  | MaxLength: 63 <br />Pattern: `^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$` <br />Optional: \{\} <br /> |
| `labels` _object (keys:string, values:string)_ | Labels are added to every node. |  | Optional: \{\} <br /> |
| `taints` _[Taint](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#taint-v1-core) array_ | Taints are added to every node. |  | Optional: \{\} <br /> |
| `extendedResources` _object (keys:[ResourceName](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#resourcename-v1-core), values:[ResourceCount](#resourcecount))_ | ExtendedResources are what every node will offer to pods once a device plugin runs on it, for<br />example `nvidia.com/gpu: 1`. With it, a pool grows for pods that ask for one before it has a<br />node, and a new node isn't counted as ready for pods before it offers them. The operator<br />only counts on them: offering them is up to the device plugin. |  | MaxProperties: 8 <br />Optional: \{\} <br /> |


#### KubernetesPackages



KubernetesPackages is an apt, dnf or zypper repository with the packages of Kubernetes.



_Appears in:_
- [KubeadmJoin](#kubeadmjoin)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `url` _string_ | URL of the repository, for example `https://mirror.example.com/kubernetes/\{minor\}/deb`.<br />`\{minor\}` stands for the cluster's minor version, such as `v1.36`, and `\{type\}` for `deb` or<br />`rpm`, whichever the host uses. The hosts must trust the server's certificate. |  | MaxLength: 500 <br />Pattern: `^https?://[a-zA-Z0-9.-]+(:[0-9]\{1,5\})?(/([a-zA-Z0-9._~:%+=-]\|\\{minor\\}\|\\{type\\})*)*$` <br /> |
| `key` _string_ | Key is the public key that the repository is signed with, ASCII-armored. When unset, hosts<br />get it from the repository and trust it: `Release.key`, or `repodata/repomd.xml.key` for the others. |  | MaxLength: 50000 <br />Pattern: `^\s*-----BEGIN PGP PUBLIC KEY BLOCK-----` <br />Optional: \{\} <br /> |


#### KubernetesVersions



KubernetesVersions are what the operator knows about the newest patch versions.



_Appears in:_
- [HostConfigStatus](#hostconfigstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `version` _string_ | Version is what new nodes get. |  | Optional: \{\} <br /> |
| `waiting` _[WaitingVersion](#waitingversion) array_ | Waiting are newer versions that the operator hasn't known for `minAge` yet. |  | Optional: \{\} <br /> |
| `checkedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | CheckedAt is when the operator last looked for new versions. |  | Optional: \{\} <br /> |
| `message` _string_ | Message says why the last check failed. |  | Optional: \{\} <br /> |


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
- [ExtraNetworkSpec](#extranetworkspec)
- [TemplatePreparation](#templatepreparation)
- [VMNetworkSpec](#vmnetworkspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `bridge` _string_ | Bridge is the Proxmox bridge the interface is attached to. | vmbr0 | Pattern: `^[a-zA-Z][a-zA-Z0-9_.-]*$` <br />Optional: \{\} <br /> |
| `vlan` _integer_ | VLAN is the VLAN tag of the interface. Unset means untagged. |  | Maximum: 4094 <br />Minimum: 1 <br />Optional: \{\} <br /> |
| `model` _string_ | Model is the emulated network card. | virtio | Enum: [virtio e1000 e1000e rtl8139 vmxnet3] <br />Optional: \{\} <br /> |
| `mtu` _integer_ | MTU is the largest packet that the interface sends, for example 9000 on a storage<br />network. The bridge must allow it. Unset means 1500, or what DHCP says. |  | Maximum: 65520 <br />Minimum: 576 <br />Optional: \{\} <br /> |


#### NodeOffer



NodeOffer is what nodes of one VM size offer to pods.



_Appears in:_
- [VMNodePoolStatus](#vmnodepoolstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cores` _integer_ | Cores, Memory and DiskSize are the VM size it is about, as in the spec. |  |  |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory of the VM. |  |  |
| `diskSize` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | DiskSize of the VM. |  | Optional: \{\} <br /> |


#### NodeVersions



NodeVersions are the versions of the packages a node gets.



_Appears in:_
- [KubeadmJoin](#kubeadmjoin)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `kubernetes` _string_ | Kubernetes is the version of kubeadm and kubelet, for example `1.36.4`. Its minor<br />version must be the cluster's. `Cluster` is the API server's own version. `Latest` is the<br />newest patch version of the cluster's minor version; the operator must be allowed to<br />look for it. |  | Pattern: `^(Cluster\|Latest\|[0-9]\{1,3\}\.[0-9]\{1,3\}\.[0-9]\{1,3\})$` <br />Optional: \{\} <br /> |
| `minAge` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#duration-v1-meta)_ | MinAge is how long the operator must have known a version before `Latest` takes it, in<br />case it has a problem. The default is 168h, a week. |  | Optional: \{\} <br /> |
| `containerd` _string_ | Containerd is the version of containerd, for example `2.2.1`. The host's package sources<br />must have it. |  | Pattern: `^[0-9]\{1,3\}\.[0-9]\{1,3\}\.[0-9]\{1,3\}$` <br />Optional: \{\} <br /> |


#### NodeWeight

_Underlying type:_ _integer_

NodeWeight is how strongly a Proxmox node is preferred.

_Validation:_
- Maximum: 100
- Minimum: 0

_Appears in:_
- [Placement](#placement)



#### OutdatedPolicy

_Underlying type:_ _string_

OutdatedPolicy is what happens to outdated VMs.

_Validation:_
- Enum: [Keep Replace]

_Appears in:_
- [Disruption](#disruption)

| Field | Description |
| --- | --- |
| `Keep` | OutdatedKeep leaves outdated VMs as they are.<br /> |
| `Replace` | OutdatedReplace replaces them.<br /> |


#### OutdatedReason

_Underlying type:_ _string_

OutdatedReason is what a VM was built from that has changed since, or why else it is to be
replaced.

_Validation:_
- Enum: [Configuration Template Versions Requested Maintenance]

_Appears in:_
- [VMStatus](#vmstatus)

| Field | Description |
| --- | --- |
| `Configuration` | OutdatedConfiguration means the VMNodePool's `vm` or the CloudInitConfig changed.<br /> |
| `Template` | OutdatedTemplate means new VMs are cloned from another template.<br /> |
| `Versions` | OutdatedVersions means the Kubernetes node has other versions than the HostConfig's<br />`kubeadmJoin.versions`.<br /> |
| `Requested` | OutdatedRequested means the VMNodePool's annotation `pvekit.dev/replace` names the VM.<br /> |
| `Maintenance` | OutdatedMaintenance means the VMNodePool's annotation `pvekit.dev/proxmox-maintenance`<br />names the VM's Proxmox node.<br /> |


#### PCIDevice



PCIDevice is a PCI device of the Proxmox node that a VM gets for itself.



_Appears in:_
- [VMSpec](#vmspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `mapping` _string_ | Mapping is the name of a PCI resource mapping in Proxmox. The VM gets one of its devices<br />that is free. List it twice for two of them. |  | MaxLength: 128 <br />Pattern: `^[A-Za-z][A-Za-z0-9_-]+$` <br /> |


#### Placement



Placement chooses the Proxmox nodes VMs run on.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `nodes` _string array_ | Nodes are the Proxmox nodes VMs may run on. When empty, any node the operator<br />can see may be used. |  | Optional: \{\} <br /> |
| `strategy` _[PlacementStrategy](#placementstrategy)_ | Strategy says which of the Proxmox nodes that can take a new VM gets it. `Spread`, the<br />default, takes the one with the fewest VMs of the pool, then the one with the most free<br />memory. `Pack` takes the one with the most VMs of the pool, as long as the memory of a<br />new one fits. `MostFreeMemory` and `MostFreeCPU` take the one with the most of it left. |  | Enum: [Spread Pack MostFreeMemory MostFreeCPU] <br />Optional: \{\} <br /> |
| `weights` _object (keys:string, values:[NodeWeight](#nodeweight))_ | Weights prefer some Proxmox nodes over others: one with the weight 3 gets about three<br />times as many of the pool's VMs as one with the weight 1, which is the default. A node with<br />the weight 0 is only used when no other one can be. They only affect new VMs. |  | MaxProperties: 100 <br />Optional: \{\} <br /> |
| `minFreeMemory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | MinFreeMemory is how much memory must stay free on a Proxmox node once a new VM has got<br />its memory. Nodes with less aren't used. `0` only makes sure that the VM fits. When it<br />isn't set, memory isn't checked. |  | Optional: \{\} <br /> |
| `maxVMsPerNode` _integer_ | MaxVMsPerNode is how many of the pool's VMs may be on one Proxmox node. Nodes that have as<br />many aren't used for new ones. VMs that are being deleted count until they are gone.<br />Lowering it doesn't delete any. |  | Minimum: 1 <br />Optional: \{\} <br /> |


#### PlacementStrategy

_Underlying type:_ _string_

PlacementStrategy says which Proxmox node gets a new VM.

_Validation:_
- Enum: [Spread Pack MostFreeMemory MostFreeCPU]

_Appears in:_
- [Placement](#placement)

| Field | Description |
| --- | --- |
| `Spread` |  |
| `Pack` |  |
| `MostFreeMemory` |  |
| `MostFreeCPU` |  |


#### PlannedVMs



PlannedVMs are VMs of one size that pending pods need.



_Appears in:_
- [VMNodePoolStatus](#vmnodepoolstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cores` _integer_ | Cores is the number of CPU cores. |  | Maximum: 512 <br />Minimum: 1 <br /> |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory is the VM's memory, a whole number of MiB. |  |  |
| `count` _integer_ | Count is how many of them there will be. |  |  |


#### Playbook



Playbook is an Ansible playbook.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `inline` _string_ | Inline is the playbook's YAML. |  | MinLength: 1 <br />Optional: \{\} <br /> |
| `configMapRef` _[KeyReference](#keyreference)_ | ConfigMapRef selects a ConfigMap key that holds the playbook's YAML. A change to<br />it configures the hosts again, within the operator's resync period. |  | Optional: \{\} <br /> |


#### PoolNodeVersions



PoolNodeVersions are the versions new Kubernetes nodes of a pool get.



_Appears in:_
- [VMNodePoolStatus](#vmnodepoolstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `kubernetes` _string_ | Kubernetes is the version of kubeadm and kubelet. |  | Optional: \{\} <br /> |
| `containerd` _string_ | Containerd is the version of containerd. |  | Optional: \{\} <br /> |
| `since` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | Since is when the operator first saw these. Only VMs that are older can be outdated<br />because of them. |  |  |


#### PoolResources



PoolResources are the resources a pool's VMs have in total.



_Appears in:_
- [VMNodePoolStatus](#vmnodepoolstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cores` _integer_ | Cores is the total number of CPU cores. |  |  |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory is the total memory. |  |  |


#### Proxy



Proxy is an HTTP proxy.



_Appears in:_
- [K3sJoin](#k3sjoin)
- [KubeadmJoin](#kubeadmjoin)
- [RKE2Join](#rke2join)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `url` _string_ | URL of the proxy, for example `http://proxy.example.com:3128`. It is used for http and https.<br />A login belongs in LoginSecretRef. |  | MaxLength: 300 <br />Pattern: `^https?://[a-zA-Z0-9.-]+(:[0-9]\{1,5\})?/?$` <br /> |
| `noProxy` _string array_ | NoProxy are names, domains (`.example.com`), IP addresses and networks (`192.0.2.0/24`) that hosts<br />reach directly. The API server is always one of them. apt only knows names and addresses. |  | MaxItems: 100 <br />items:MaxLength: 253 <br />items:Pattern: `^[a-zA-Z0-9.:/-]+$` <br />Optional: \{\} <br /> |
| `loginSecretRef` _[ProxyLoginReference](#proxyloginreference)_ | LoginSecretRef is a Secret in the operator's namespace with the keys `username` and `password`,<br />for a proxy that needs a login. |  | Optional: \{\} <br /> |


#### ProxyLoginReference



ProxyLoginReference names the Secret with a proxy's login.



_Appears in:_
- [Proxy](#proxy)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the Secret. |  | MinLength: 1 <br /> |


#### RKE2Join



RKE2Join configures how hosts join the RKE2 cluster the operator runs in.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `serverURL` _string_ | ServerURL is the address of an RKE2 server, or of what stands in front of several, for example<br />`https://rke2.example.com:9345`. Nodes register at<br />port 9345, not at the API server's 6443. The hosts must reach both. |  | MaxLength: 300 <br />Pattern: `^https://[a-zA-Z0-9.-]+(:[0-9]\{1,5\})?$` <br /> |
| `version` _string_ | Version of RKE2, for example `1.36.8+rke2r1`. Its minor version must be the cluster's.<br />`Cluster` is the API server's own version. When unset, hosts get that too, but nodes that<br />joined already aren't outdated when the cluster gets another one. |  | Pattern: `^(Cluster\|[0-9]\{1,3\}\.[0-9]\{1,3\}\.[0-9]\{1,3\}\+rke2r[0-9]\{1,3\})$` <br />Optional: \{\} <br /> |
| `downloadURL` _string_ | DownloadURL is where hosts get RKE2 from: the file `v<version>/rke2.linux-amd64.tar.gz` below it, and the checksums<br />`v<version>/sha256sum-amd64.txt`. The default is the project's releases on GitHub. A host that has the<br />version in /usr/local/bin/rke2 already downloads nothing. |  | MaxLength: 500 <br />Pattern: `^https://[a-zA-Z0-9.-]+(:[0-9]\{1,5\})?(/[a-zA-Z0-9._~-]+)*/?$` <br />Optional: \{\} <br /> |
| `proxy` _[Proxy](#proxy)_ | Proxy is the HTTP proxy for that download and for the images. The default is the operator's.<br />Hosts always reach the server directly. |  | Optional: \{\} <br /> |
| `images` _[ImageSources](#imagesources)_ | Images is where RKE2 gets images from. The default is the operator's. |  | Optional: \{\} <br /> |
| `labels` _object (keys:string, values:string)_ | Labels are added to the nodes. With VMNodePoolRef, the pool's labels are added too. |  | Optional: \{\} <br /> |


#### RegistryMirror



RegistryMirror is a server that has the images of a registry.



_Appears in:_
- [ImageSources](#imagesources)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `registry` _string_ | Registry as it is in the images' names, for example `registry.k8s.io` or `docker.io`. `*` is<br />every registry without a mirror of its own. |  | MaxLength: 253 <br />Pattern: `^(\*\|[a-zA-Z0-9][a-zA-Z0-9.-]*(:[0-9]\{1,5\})?)$` <br /> |
| `url` _string_ | URL of the mirror, for example `https://mirror.example.com`. With a path, it is the complete<br />address of the registry's API, for example `https://mirror.example.com/v2/k8s`. |  | MaxLength: 500 <br />Pattern: `^https?://[a-zA-Z0-9.-]+(:[0-9]\{1,5\})?(/[a-zA-Z0-9._~-]+)*/?$` <br /> |
| `ca` _string_ | CA is the certificate (PEM) of the authority that signed the mirror's certificate, when the hosts<br />don't trust it already. |  | MaxLength: 50000 <br />Pattern: `^\s*-----BEGIN CERTIFICATE-----` <br />Optional: \{\} <br /> |


#### Repair



Repair says when unhealthy VMs are repaired.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `after` _string_ | After is how long a VM must be unhealthy before it is restarted, and how long that may<br />take to help before the VM is replaced. At least `1m`. | 10m | MaxLength: 20 <br />Pattern: `^([0-9]\{1,6\}(s\|m\|h))+$` <br />Optional: \{\} <br /> |
| `maxUnhealthy` _string_ | MaxUnhealthy is how many VMs may be unhealthy at the same time for one to be repaired: a<br />number, or a percentage of the pool's VMs, rounded up. With more, the cause is probably<br />something else, such as the network, and the operator repairs none. | 40% | Pattern: `^([0-9]\{1,5\}\|[0-9]\{1,2\}%\|100%)$` <br />Optional: \{\} <br /> |


#### ResourceCount

_Underlying type:_ _integer_

ResourceCount is how many of an extended resource a node offers.

_Validation:_
- Minimum: 1

_Appears in:_
- [KubernetesNode](#kubernetesnode)



#### Rollout



Rollout is how a change reaches hosts that are configured already. New hosts never wait.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `maxUnavailable` _string_ | MaxUnavailable is how many hosts may be configured or not available at the same time: a<br />number, or a percentage of the HostConfig's hosts, rounded up. A host isn't available<br />while its VM isn't Ready and, with KubeadmJoin, while its node isn't Ready. | 1 | Pattern: `^([1-9][0-9]\{0,4\}\|[1-9][0-9]?%\|100%)$` <br />Optional: \{\} <br /> |
| `drain` _boolean_ | Drain moves the pods off a host's node before a changed configuration goes to it, and lets<br />pods on the node again when it is Ready after the run. Needs kubeadmJoin, k3sJoin or rke2Join. |  | Optional: \{\} <br /> |


#### SSHKeyReference



SSHKeyReference selects an SSH private key in a Secret.



_Appears in:_
- [SSHSpec](#sshspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the Secret, in the operator's namespace. |  | MinLength: 1 <br /> |
| `key` _string_ | Key in the Secret. | ssh-privatekey | Optional: \{\} <br /> |


#### SSHSpec



SSHSpec is how to log in to the hosts.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `user` _string_ | User to log in as. Unless it is root, it needs passwordless sudo. |  | MaxLength: 32 <br />Pattern: `^[a-z_][a-z0-9_-]*$` <br /> |
| `privateKeySecretRef` _[SSHKeyReference](#sshkeyreference)_ | PrivateKeySecretRef selects the private key, without a passphrase, in a Secret in<br />the operator's namespace. The key defaults to `ssh-privatekey`, the one a<br />`kubernetes.io/ssh-auth` Secret uses. |  |  |
| `knownHosts` _string_ | KnownHosts are the hosts' public keys, in the format of an OpenSSH known_hosts<br />file. When set, hosts whose key is missing or different are refused. When unset,<br />any host key is accepted, which doesn't protect against an impersonated host. |  | Optional: \{\} <br /> |


#### Scaling



Scaling adds VMs to a pool beyond its Replicas.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `pendingPods` _boolean_ | PendingPods adds VMs for pods that the scheduler finds no node for, when they would<br />fit on a VM of this pool. It needs Limits.MaxVMs, a HostConfig that joins the VMs to<br />Kubernetes, and the Helm value `scaleForPendingPods`. Disruption says when the<br />VMs go again. |  | Optional: \{\} <br /> |
| `sizes` _[VMSize](#vmsize) array_ | Sizes are other sizes that VMs for pending pods can have, besides the one in VM. For all<br />waiting pods together, the operator takes the VMs that need the least memory and cores.<br />Replicas always have the size in VM. |  | MaxItems: 10 <br />Optional: \{\} <br /> |


#### TemplateImage



TemplateImage is a disk image on a web server.



_Appears in:_
- [VMTemplateSpec](#vmtemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `url` _string_ | URL of the image. A Proxmox node downloads it. |  | MaxLength: 2048 <br />Pattern: `^https://[^\s/?#@]+/\S+$` <br /> |
| `checksum` _string_ | Checksum of the image, `sha256:` or `sha512:` and the hexadecimal digits. An image that<br />doesn't match is never used. |  | Pattern: `^(sha256:[0-9a-f]\{64\}\|sha512:[0-9a-f]\{128\})$` <br /> |
| `format` _string_ | Format of the image. Most cloud images are qcow2, also when they are called `.img`. | qcow2 | Enum: [qcow2 raw vmdk] <br />Optional: \{\} <br /> |


#### TemplatePhase

_Underlying type:_ _string_

TemplatePhase says how far the template on one node is.

_Validation:_
- Enum: [Downloading Importing Preparing Converting Ready Failed Deleting]

_Appears in:_
- [BuiltTemplate](#builttemplate)

| Field | Description |
| --- | --- |
| `Downloading` |  |
| `Importing` |  |
| `Preparing` |  |
| `Converting` |  |
| `Ready` |  |
| `Failed` |  |
| `Deleting` |  |


#### TemplatePreparation



TemplatePreparation is what happens in a VM before it becomes a template.



_Appears in:_
- [VMTemplateSpec](#vmtemplatespec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `userData` _string_ | UserData is a cloud-config document (it must start with `#cloud-config`). The operator adds<br />the QEMU guest agent. When a command in `runcmd` fails, so does the build. Don't put<br />secrets in it. |  | MaxLength: 65536 <br />MinLength: 1 <br /> |
| `isoStorage` _string_ | ISOStorage is the Proxmox storage for the ISO with UserData, which is deleted afterwards. It<br />must allow the `iso` content type. |  | MaxLength: 100 <br />Pattern: `^[a-zA-Z][a-zA-Z0-9_.-]*[a-zA-Z0-9]$` <br /> |
| `network` _[NetworkSpec](#networkspec)_ | Network is where the VM gets its address, from DHCP, and downloads packages. | \{  \} | Optional: \{\} <br /> |
| `cores` _integer_ | Cores is the number of CPU cores that the VM has while it's prepared. | 2 | Maximum: 512 <br />Minimum: 1 <br />Optional: \{\} <br /> |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory that the VM has while it's prepared, a whole number of MiB. | 2Gi | Optional: \{\} <br /> |
| `diskSize` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | DiskSize grows the disk first, when the image's is smaller. VMs can't have a smaller disk than<br />the template. A whole number of MiB. |  | Optional: \{\} <br /> |
| `timeout` _[Duration](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#duration-v1-meta)_ | Timeout is how long it may take, from the VM's start. | 30m | Optional: \{\} <br /> |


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


#### VMNetworkSpec



VMNetworkSpec configures the first network interface of a VMNodePool's VMs.



_Appears in:_
- [CloudInitConfigSpec](#cloudinitconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `bridge` _string_ | Bridge is the Proxmox bridge the interface is attached to. | vmbr0 | Pattern: `^[a-zA-Z][a-zA-Z0-9_.-]*$` <br />Optional: \{\} <br /> |
| `vlan` _integer_ | VLAN is the VLAN tag of the interface. Unset means untagged. |  | Maximum: 4094 <br />Minimum: 1 <br />Optional: \{\} <br /> |
| `model` _string_ | Model is the emulated network card. | virtio | Enum: [virtio e1000 e1000e rtl8139 vmxnet3] <br />Optional: \{\} <br /> |
| `mtu` _integer_ | MTU is the largest packet that the interface sends, for example 9000 on a storage<br />network. The bridge must allow it. Unset means 1500, or what DHCP says. |  | Maximum: 65520 <br />Minimum: 576 <br />Optional: \{\} <br /> |
| `ipv4` _[IPv4Spec](#ipv4spec)_ | IPv4, when set, gives each VM a static address from a range, instead of one from DHCP. |  | Optional: \{\} <br /> |


#### VMNodePool



VMNodePool is a pool of identical Proxmox VMs built from a CloudInitConfig. The
operator keeps Replicas VMs and, when the VMs join Kubernetes, adds and removes VMs
for pending pods within Limits.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `pvekit.dev/v1alpha1` | | |
| `kind` _string_ | `VMNodePool` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[VMNodePoolSpec](#vmnodepoolspec)_ |  |  |  |
| `status` _[VMNodePoolStatus](#vmnodepoolstatus)_ |  |  |  |


#### VMNodePoolReference



VMNodePoolReference names a VMNodePool.



_Appears in:_
- [HostConfigSpec](#hostconfigspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the VMNodePool. |  | MinLength: 1 <br /> |


#### VMNodePoolSpec



VMNodePoolSpec describes a pool of identical Proxmox VMs.



_Appears in:_
- [VMNodePool](#vmnodepool)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cloudInitConfigRef` _[CloudInitConfigReference](#cloudinitconfigreference)_ | CloudInitConfigRef names the CloudInitConfig the VMs are built from. |  |  |
| `replicas` _integer_ | Replicas is the number of VMs in the pool: the operator creates and deletes VMs<br />until it has exactly this many. With Scaling, it is the smallest number. | 0 | Minimum: 0 <br />Optional: \{\} <br /> |
| `vmNames` _string array_ | VMNames are names for the pool's VMs, for example `worker-4`. A new VM takes the<br />first name in the list that no VM has; when all are taken, it gets a generated<br />name. A VM keeps its name for life: changing the list only affects new VMs. |  | MaxItems: 200 <br />items:MaxLength: 63 <br />items:Pattern: `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$` <br />Optional: \{\} <br /> |
| `vmNamePrefix` _string_ | VMNamePrefix starts the generated names, which are the prefix, `-` and five<br />random characters: `worker` gives `worker-7xk2p`. Defaults to the VMNodePool's<br />name. Changing it only affects new VMs. |  | MaxLength: 57 <br />Pattern: `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$` <br />Optional: \{\} <br /> |
| `vmNameTemplate` _string_ | VMNameTemplate makes the generated names from what is known about a VM, for example<br />`\{proxmoxNode\}-worker-\{random\}`. The placeholders are `\{pool\}`, `\{config\}`, `\{cpu\}`,<br />`\{memory\}` (in MiB), `\{random\}`, `\{proxmoxNode\}`, `\{vmid\}` and `\{ip\}`. It needs<br />`\{random\}`, `\{vmid\}` or `\{ip\}`, so that no two VMs get the same name. With `\{ip\}`, a VM<br />gets its name at its first boot. Use it instead of VMNamePrefix.<br />Changing it only affects new VMs. |  | MaxLength: 150 <br />Pattern: `^([a-z0-9]\|\\{(pool\|config\|cpu\|memory\|random\|proxmoxNode\|vmid\|ip)\\})(([-a-z0-9]\|\\{(pool\|config\|cpu\|memory\|random\|proxmoxNode\|vmid\|ip)\\})*([a-z0-9]\|\\{(pool\|config\|cpu\|memory\|random\|proxmoxNode\|vmid\|ip)\\}))?$` <br />Optional: \{\} <br /> |
| `limits` _[Limits](#limits)_ | Limits cap the pool's total size. The operator never creates a VM that would<br />take the pool over any of them. |  | Optional: \{\} <br /> |
| `scaling` _[Scaling](#scaling)_ | Scaling adds VMs beyond Replicas, up to Limits. |  | Optional: \{\} <br /> |
| `vm` _[VMSpec](#vmspec)_ | VM is the size of every VM in the pool. |  |  |
| `placement` _[Placement](#placement)_ | Placement chooses the Proxmox nodes the VMs run on. |  | Optional: \{\} <br /> |
| `kubernetes` _[KubernetesNode](#kubernetesnode)_ | Kubernetes sets the labels and taints of the nodes the VMs register as. It<br />only applies when the CloudInitConfig joins VMs to Kubernetes. |  | Optional: \{\} <br /> |
| `disruption` _[Disruption](#disruption)_ | Disruption controls when the operator removes VMs that aren't needed, and what happens to<br />outdated ones. | \{  \} | Optional: \{\} <br /> |
| `repair` _[Repair](#repair)_ | Repair restarts VMs that stay unhealthy, and replaces them when that doesn't help. A VM is<br />unhealthy while its Kubernetes node isn't Ready, when it failed and has no node, or when it had<br />joined and its node was deleted. Without this field, the operator only reports them. |  | Optional: \{\} <br /> |
| `failover` _[Failover](#failover)_ | Failover replaces the VMs of a Proxmox node that is offline with new ones on other nodes. The old<br />VMs are deleted when their node is back. Without this field, the pool waits for the node. |  | Optional: \{\} <br /> |


#### VMNodePoolStatus



VMNodePoolStatus is the observed state of a VMNodePool.



_Appears in:_
- [VMNodePool](#vmnodepool)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `replicas` _integer_ | Replicas is the number of VMs in the pool, in any phase. |  | Optional: \{\} <br /> |
| `readyReplicas` _integer_ | ReadyReplicas is the number of VMs in the Ready phase. |  | Optional: \{\} <br /> |
| `outdatedVMs` _integer_ | OutdatedVMs is the number of VMs that were built from an older configuration or template. |  | Optional: \{\} <br /> |
| `nodeVersions` _[PoolNodeVersions](#poolnodeversions)_ | NodeVersions are the versions that new Kubernetes nodes of the pool get, when the<br />HostConfig sets them. |  | Optional: \{\} <br /> |
| `extraVMs` _integer_ | ExtraVMs is 1 while the pool has, or gets, one VM more to replace an outdated one. |  | Optional: \{\} <br /> |
| `emptiedProxmoxNodes` _string_ | EmptiedProxmoxNodes is the value of the annotation `pvekit.dev/proxmox-maintenance` once<br />the pool has no VM on the Proxmox nodes it names. |  | Optional: \{\} <br /> |
| `desiredReplicas` _integer_ | DesiredReplicas is the number of VMs the pool should have with Scaling: Replicas, or<br />more when pending pods needed them. |  | Optional: \{\} <br /> |
| `plannedVMs` _[PlannedVMs](#plannedvms) array_ | PlannedVMs are the VMs to create for pending pods, when Scaling has Sizes. |  | Optional: \{\} <br /> |
| `resources` _[PoolResources](#poolresources)_ | Resources are the resources the pool's VMs have in total; Limits are checked<br />against them. |  | Optional: \{\} <br /> |
| `nodeOffer` _[NodeOffer](#nodeoffer)_ | NodeOffer is what the pool's Kubernetes nodes have offered to pods. With Scaling, it tells<br />what a new VM will offer, also while the pool has none. |  | Optional: \{\} <br /> |
| `sizeOffers` _[NodeOffer](#nodeoffer) array_ | SizeOffers are the same for the VMs of Scaling's Sizes. |  | Optional: \{\} <br /> |
| `createFailures` _[CreateFailures](#createfailures)_ | CreateFailures exists with Scaling, from a VM that couldn't be created until one is<br />Ready or the spec changes. |  | Optional: \{\} <br /> |
| `vms` _[VMStatus](#vmstatus) array_ | VMs are the pool's VMs. |  | Optional: \{\} <br /> |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#condition-v1-meta) array_ | Conditions describe the pool's state. `Ready` is true when every VM is Ready<br />and the pool has all the VMs it should have. `ScalingForPendingPods` says what<br />Scaling does, `OutOfRoom` that no Proxmox node can take another VM,<br />`ReplacingOutdated` how far the replacement of outdated VMs is, and `RepairingVMs`<br />what is done about unhealthy ones. |  | Optional: \{\} <br /> |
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


#### VMSize



VMSize is a size that a VM can have.



_Appears in:_
- [PlannedVMs](#plannedvms)
- [Scaling](#scaling)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cores` _integer_ | Cores is the number of CPU cores. |  | Maximum: 512 <br />Minimum: 1 <br /> |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory is the VM's memory, a whole number of MiB. |  |  |


#### VMSpec



VMSpec is the size and hardware of a VM.



_Appears in:_
- [VMNodePoolSpec](#vmnodepoolspec)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `cores` _integer_ | Cores is the number of CPU cores. | 2 | Maximum: 512 <br />Minimum: 1 <br />Optional: \{\} <br /> |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory is the VM's memory, a whole number of MiB (for example `4Gi` or<br />`3072Mi`). |  |  |
| `diskSize` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | DiskSize grows the template's boot disk to this size. Disks are never shrunk;<br />when unset or smaller than the template's disk, the disk keeps its size. |  | Optional: \{\} <br /> |
| `extraDisks` _[ExtraDisk](#extradisk) array_ | ExtraDisks are more, empty disks for each VM. They are deleted with it. |  | MaxItems: 8 <br />Optional: \{\} <br /> |
| `pciDevices` _[PCIDevice](#pcidevice) array_ | PCIDevices are devices of the Proxmox node that each VM gets for itself, such as a GPU.<br />VMs are only created on Proxmox nodes that have them free. |  | MaxItems: 8 <br />Optional: \{\} <br /> |
| `cpuType` _string_ | CPUType is the Proxmox CPU type, for example `host` or `x86-64-v2-AES`. When<br />unset, the template's CPU type is kept. If that has none either, Proxmox uses<br />a basic model that much of today's software doesn't run on. |  | MinLength: 1 <br />Optional: \{\} <br /> |
| `startOnBoot` _boolean_ | StartOnBoot starts the VM when its Proxmox node boots. | true | Optional: \{\} <br /> |
| `tags` _string array_ | Tags are added to the VMs in Proxmox, next to the operator's own tags and those of<br />the CloudInitConfig. A change only reaches VMs that are created afterwards. |  | items:Pattern: `^[a-z0-9_][a-z0-9_.+-]*$` <br />Optional: \{\} <br /> |


#### VMStatus



VMStatus is the observed state of one VM in a pool.



_Appears in:_
- [VMNodePoolStatus](#vmnodepoolstatus)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `name` _string_ | Name of the VM in Proxmox. It is also the hostname and, when the VM joins<br />Kubernetes, the node name. |  |  |
| `initialName` _string_ | InitialName is the name the VM was created with, when it got another one at its first<br />boot, see VMNameTemplate. Its cloud-init ISO is named after it. |  | Optional: \{\} <br /> |
| `vmid` _integer_ | VMID of the VM in Proxmox. |  |  |
| `node` _string_ | Node is the Proxmox node the VM runs on. |  |  |
| `cores` _integer_ | Cores is how many CPU cores the VM has in Proxmox, once it is configured. VMs keep their<br />size when the pool gets another one. |  | Optional: \{\} <br /> |
| `memory` _[Quantity](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#quantity-resource-api)_ | Memory is how much memory the VM has in Proxmox, once it is configured. |  | Optional: \{\} <br /> |
| `phase` _[VMPhase](#vmphase)_ | Phase is where the VM is in its life. |  | Enum: [Creating Starting Joining Ready Deleting Failed] <br /> |
| `addresses` _string array_ | Addresses are the IP addresses of the VM's first network interface, as its<br />QEMU guest agent reports them: IPv4 first, without loopback and link-local<br />addresses. |  | Optional: \{\} <br /> |
| `assignedAddress` _string_ | AssignedAddress is the static address that the operator chose for the VM, from the range in<br />its CloudInitConfig. It's free again when the VM is gone. |  | Optional: \{\} <br /> |
| `extraAddresses` _string array_ | ExtraAddresses are the static addresses that the operator chose for the interfaces in<br />ExtraNetworks of the CloudInitConfig, in the same order. |  | Optional: \{\} <br /> |
| `pciDevices` _string array_ | PCIDevices are the PCI resource mappings that the VM has a device of, one entry per device. |  | Optional: \{\} <br /> |
| `takenAddress` _string_ | TakenAddress is an address that the VM got although the cluster already used it. The VM is<br />kept off, and replaced later. |  | Optional: \{\} <br /> |
| `hostKeys` _string array_ | HostKeys are the VM's public SSH host keys, as its QEMU guest agent reports them.<br />HostConfigs only accept these. |  | Optional: \{\} <br /> |
| `hostKeysMessage` _string_ | HostKeysMessage says why the VM's SSH host keys can't be known. HostConfigs then<br />accept any key from it. |  | Optional: \{\} <br /> |
| `createdAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | CreatedAt is when the operator created the VM. |  | Optional: \{\} <br /> |
| `startedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | StartedAt is when the operator last started the VM. |  | Optional: \{\} <br /> |
| `drainStartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | DrainStartedAt is when the operator began to drain the VM's Kubernetes node. |  | Optional: \{\} <br /> |
| `emptySince` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | EmptySince is since when the VM's Kubernetes node has run nothing but DaemonSet pods,<br />in pools whose empty nodes are removed. |  | Optional: \{\} <br /> |
| `underusedSince` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | UnderusedSince is since when all pods on the VM's Kubernetes node have had room on other<br />nodes, in pools whose underused nodes are removed. |  | Optional: \{\} <br /> |
| `lostSince` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | LostSince is since when the VM's Proxmox node has been offline and its Kubernetes node not<br />Ready, in pools with Failover. |  | Optional: \{\} <br /> |
| `unhealthySince` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | UnhealthySince is since when the VM has been unhealthy, in pools with Repair. |  | Optional: \{\} <br /> |
| `restartedAt` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | RestartedAt is when the operator last restarted the VM because it was unhealthy. It is<br />forgotten when the VM has been well an hour later. |  | Optional: \{\} <br /> |
| `outdated` _[OutdatedReason](#outdatedreason) array_ | Outdated is what has changed since the VM was built. A new VM would be another one: its<br />`Configuration` or its `Template` differs. Disruption.Outdated says what happens to it.<br />A VM that is `Requested` is replaced in any case. |  | Enum: [Configuration Template Versions Requested Maintenance] <br />Optional: \{\} <br /> |
| `message` _string_ | Message explains the phase, for example why the VM failed. |  | Optional: \{\} <br /> |


#### VMTemplate



VMTemplate is a Proxmox VM template that the operator builds from a cloud image. In Proxmox,
the template has the VMTemplate's name, so CloudInitConfigs select it with `template.name`.





| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `apiVersion` _string_ | `pvekit.dev/v1alpha1` | | |
| `kind` _string_ | `VMTemplate` | | |
| `metadata` _[ObjectMeta](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#objectmeta-v1-meta)_ | Refer to Kubernetes API documentation for fields of `metadata`. |  |  |
| `spec` _[VMTemplateSpec](#vmtemplatespec)_ |  |  |  |
| `status` _[VMTemplateStatus](#vmtemplatestatus)_ |  |  |  |


#### VMTemplateSpec



VMTemplateSpec describes a Proxmox VM template that the operator builds from a
distribution's cloud image.



_Appears in:_
- [VMTemplate](#vmtemplate)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `image` _[TemplateImage](#templateimage)_ | Image is the cloud image. Another checksum builds a new template, which replaces<br />the old one once it's done. |  |  |
| `storage` _string_ | Storage is the Proxmox storage for the template's disk. It must allow the `images`<br />content type. It can't be changed: create another VMTemplate instead. |  | MaxLength: 100 <br />Pattern: `^[a-zA-Z][a-zA-Z0-9_.-]*[a-zA-Z0-9]$` <br /> |
| `imageStorage` _string_ | ImageStorage is the Proxmox storage that nodes download the image to. It must allow<br />the `import` content type. The image is deleted once the templates are built, if the<br />token may delete on the storage. |  | MaxLength: 100 <br />Pattern: `^[a-zA-Z][a-zA-Z0-9_.-]*[a-zA-Z0-9]$` <br /> |
| `cpuType` _string_ | CPUType is the Proxmox CPU type of the template, for example `x86-64-v2-AES` or `host`. VMs get<br />it unless their VMNodePool sets another. It counts for templates built from now on. When<br />unset, Proxmox uses a basic model that much of today's software doesn't run on. |  | MaxLength: 100 <br />MinLength: 1 <br />Optional: \{\} <br /> |
| `nodes` _string array_ | Nodes are the Proxmox nodes that get a template. When unset, one node does if Storage is<br />shared, and every node that has Storage does if it isn't. |  | MaxItems: 64 <br />MinItems: 1 <br />items:MaxLength: 63 <br />items:MinLength: 1 <br />Optional: \{\} <br /> |
| `prepare` _[TemplatePreparation](#templatepreparation)_ | Prepare, when set, starts the new VM once and lets cloud-init change it, for example to<br />install packages, before it becomes a template. A change builds a new template, which<br />replaces the old one once it's done. |  | Optional: \{\} <br /> |


#### VMTemplateStatus



VMTemplateStatus is the observed state of a VMTemplate.



_Appears in:_
- [VMTemplate](#vmtemplate)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `templates` _[BuiltTemplate](#builttemplate) array_ | Templates are the templates in Proxmox, also older ones that are about to go. |  | Optional: \{\} <br /> |
| `conditions` _[Condition](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#condition-v1-meta) array_ | Conditions describe the state. `Ready` is true when every node has a template of the<br />current image. |  | Optional: \{\} <br /> |
| `observedGeneration` _integer_ | ObservedGeneration is the generation the status was computed for. |  | Optional: \{\} <br /> |


#### WaitingVersion



WaitingVersion is a version that nodes don't get yet.



_Appears in:_
- [KubernetesVersions](#kubernetesversions)

| Field | Description | Default | Validation |
| --- | --- | --- | --- |
| `version` _string_ | Version of Kubernetes. |  |  |
| `since` _[Time](https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.36/#time-v1-meta)_ | Since is when the operator first saw it. |  |  |


