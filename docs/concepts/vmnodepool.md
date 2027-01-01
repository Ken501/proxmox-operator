# VMNodePool

A VMNodePool is a pool of identical Proxmox VMs built from a
[CloudInitConfig](cloudinitconfig.md). It sets how many VMs the pool keeps, how big
they are, where they run and, for VMs that join Kubernetes, the labels and taints of
their nodes and how far the pool may grow for pending pods.

- **Scope:** cluster
- **Short name:** `vmnp` (`kubectl get vmnp`)
- **Scale subresource:** yes (`kubectl scale vmnodepool <name> --replicas N`)
- **Field reference:** [API reference → VMNodePool](../reference/api.md#vmnodepool)

## Examples

A fixed pool of plain VMs:

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: VMNodePool
metadata:
  name: web
spec:
  cloudInitConfigRef:
    name: ubuntu
  replicas: 2
  vm:
    cores: 2
    cpuType: x86-64-v2-AES
    memory: 4Gi
    diskSize: 32Gi
```

A pool of Kubernetes workers that keeps one node and grows for pending pods up to five
(a [HostConfig](hostconfig.md) with `kubeadmJoin`, `k3sJoin` or `rke2Join` joins its VMs to the cluster):

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: VMNodePool
metadata:
  name: workers
spec:
  cloudInitConfigRef:
    name: ubuntu-k8s
  replicas: 1
  limits:
    maxVMs: 5
    cores: 20
    memory: 40Gi
  scaling:
    pendingPods: true
  vm:
    cores: 4
    memory: 8Gi
    diskSize: 64Gi
    cpuType: host
  placement:
    nodes: [pve1, pve2, pve3]
  kubernetes:
    role: batch
    labels:
      workload: batch
    taints:
      - key: workload
        value: batch
        effect: NoSchedule
  disruption:
    consolidateAfter: 10m
```

The node pool's name must be a DNS label (lower-case letters, digits and `-`) of at most
57 characters: generated VM names add a 6-character suffix and are used as hostnames.

## Fields

### `cloudInitConfigRef` (required)

The name of the CloudInitConfig the VMs are built from. The node pool waits, with the
`CloudInitConfigReady` condition False, until it exists and is Ready.

### `replicas`

How many VMs the pool always has. Default `0`.

- Without Kubernetes (the CloudInitConfig has no `kubernetes`), the pool has exactly
  this many VMs.
- With Kubernetes, this is the floor: the operator adds VMs above it for pending pods
  and removes them again when they are empty, never going below it. `0` lets the pool
  scale from zero.

`kubectl scale` changes it.

### `vmNames`, `vmNamePrefix` and `vmNameTemplate`

A VM's name is also its hostname and, when it joins Kubernetes, its node name. By default
it's the node pool's name and five random characters, such as `workers-7xk2p`.

- `vmNamePrefix` replaces the first part: `vmNamePrefix: worker` gives `worker-7xk2p`.
- `vmNameTemplate` makes the whole name from what is known about the VM, see below. Set only one of
  the two.
- `vmNames` lists exact names. A new VM takes the first one that no VM of the operator has.
  When all are taken, it gets a generated name.

```yaml
spec:
  replicas: 3
  vmNames: [worker-4, worker-5]   # the third VM is worker-xxxxx
  vmNamePrefix: worker
```

They only affect new VMs: a VM keeps its name for life. When a VM with a name from the list
is deleted, the VM that replaces it takes the name again. Names must be DNS labels, and
listed ones are at most 63 characters. Don't list the name of a machine the operator doesn't
manage: two hosts would have the same name, and `kubeadm join` fails while a node with that
name is Ready.

A template can contain lower-case letters, digits, `-` and these placeholders:

| Placeholder | Value | Example |
|---|---|---|
| `{random}` | five random characters | `7xk2p` |
| `{vmid}` | the VM's ID in Proxmox | `112` |
| `{ip}` | the VM's address at its first boot, see below | `192-0-2-15` |
| `{proxmoxNode}` | the Proxmox node the VM is created on | `pve1` |
| `{pool}` | the VMNodePool's name | `workers` |
| `{config}` | the CloudInitConfig's name | `ubuntu` |
| `{cpu}` | the VM's cores | `4` |
| `{memory}` | the VM's memory in MiB | `8192` |

| `vmNameTemplate` | A VM's name |
|---|---|
| `"{pool}-{random}"` | `workers-7xk2p`, as without a template |
| `"{ip}-worker-{random}"` | `192-0-2-15-worker-7xk2p` |
| `"{proxmoxNode}-worker-{random}"` | `pve1-worker-7xk2p` |
| `"worker-{vmid}"` | `worker-112` |
| `"{pool}-{cpu}c-{memory}m-{random}"` | `workers-4c-8192m-7xk2p` |

- It needs `{random}`, `{vmid}` or `{ip}`, so that no two VMs get the same name. The VMID and the
  address of a deleted VM can go to a new one, and its name with them. With `{random}` they don't.
- In the values, capitals become lower case, and characters that a hostname can't have, such as
  dots, become `-`.
- A name has at most 63 characters. When a template makes a longer one, or without `{random}` one
  that another VM has, no VM is created, and the `Ready` condition says why (`LimitReached`).
- The name stays when a value changes, for example when the VM moves to another Proxmox node. The
  [labels](#kubernetes) are kept up to date.

With `{ip}`, a VM gets its name while it boots for the first time:

1. It is created with `vm` and its VMID in place of the address: `vm112-worker-7xk2p`.
2. At its first boot it sets its host name, with the address of its first network interface, IPv4
   if it has one.
3. The operator checks that the name fits the address, and renames the VM in Proxmox and in
   `status.vms`. `initialName` keeps the first name, which the cloud-init ISO has.
4. Then the VM is `Ready`, and a HostConfig can join it to Kubernetes under its final name.

- The name stays when the address changes, because a Kubernetes node can't be renamed. If your DHCP
  server gives a VM another address later, the name shows the old one. `status.vms` and
  `kubectl get nodes -o wide` show the current one.
- Dots and colons become `-`. An address counts as 39 characters for the limit of 63, because an
  IPv6 address can be that long. That leaves 24 for the rest.
- The image needs `ip`, `awk` and `hostnamectl`, which the usual cloud images have.
- A VM that doesn't change its host name doesn't become `Ready`; `message` in `status.vms` says so.
- Names in `vmNames` are used as they are.

### `limits`

Ceilings for the whole pool; any unset field has no limit. The operator never creates
a VM that would take the pool over one of them, and says which limit stopped it in the
`Ready` condition (`LimitReached`). `replicas` must not exceed `maxVMs`.

| Field | Meaning |
|---|---|
| `maxVMs` | most VMs |
| `cores` | most CPU cores in total |
| `memory` | most memory in total |

### `scaling`

| Field | Default | Meaning |
|---|---|---|
| `pendingPods` | `false` | add VMs beyond `replicas` for [pods that can't be scheduled](#scaling-for-pending-pods) |
| `sizes` | | up to 10 other sizes these VMs can have, each with `cores` and `memory`; see [Several sizes](#several-sizes) |

It needs three things: `limits.maxVMs`, so that a mistake can't fill your Proxmox; a
[HostConfig](hostconfig.md#joining-the-cluster) that joins the pool's VMs to Kubernetes; and the
Helm value `scaleForPendingPods`, with which the operator may read pods. `replicas` is then the
smallest number of VMs, and `status.desiredReplicas` the current one.

### `vm` (required)

| Field | Default | Meaning |
|---|---|---|
| `cores` | `2` | CPU cores, 1–512 |
| `memory` | required | memory, a whole number of MiB (`4Gi`, `3072Mi`), at least `16Mi` |
| `diskSize` | template's size | grow the boot disk to this size (whole MiB); disks are never shrunk |
| `extraDisks` | none | up to 8 more disks for each VM, see [Extra disks](#extra-disks) |
| `pciDevices` | none | up to 8 devices of the Proxmox node for each VM, such as a GPU, see [PCI devices](#pci-devices) |
| `cpuType` | template's type | Proxmox CPU type, see [CPU type](#cpu-type) |
| `startOnBoot` | `true` | start the VM when its Proxmox node boots |
| `tags` | none | Proxmox tags for this pool's VMs, besides `pvekit`, the pool's name and the [CloudInitConfig's tags](cloudinitconfig.md#tags). Lower-case letters, digits and `_ . + -`. A change only reaches new VMs |

`replicas` always have this size. VMs for pending pods can also have [others](#several-sizes).

#### Extra disks

Empty disks for each VM, for example for container images, a database, or storage software:

```yaml
spec:
  vm:
    memory: 8Gi
    extraDisks:
      - name: data
        size: 200Gi
        storage: fast-disks
```

| Field | Default | Meaning |
|---|---|---|
| `name` | required | the disk's serial number, by which the VM finds it: up to 20 lower-case letters, digits and `-` |
| `size` | required | a whole number of GiB |
| `storage` | the CloudInitConfig's | the storage in Proxmox. The token needs [a grant on it](../getting-started/installation.md#adding-templates-storages-or-vlans-later). VMs only go to Proxmox nodes that have it |
| `ssd` | `false` | tells the VM that the disk is an SSD |
| `discard` | `true` | lets the storage free what the VM deletes |

**The disks are deleted with their VM,** and all that is on them. The operator deletes VMs on its own, for example to
scale down or to replace a broken one. Keep only data on them that can be lost, or that is also elsewhere.

They are there before the VM first starts, so cloud-init can format and mount them. In the VM, each one is
`/dev/disk/by-id/pvekit-<name>`, and its partitions have `-part1` and so on after that: the operator adds a udev rule for it
to the `bootcmd` of cloud-init. Always use this name. Names like `/dev/sdb` can change with every start, and even the boot
disk isn't always `/dev/sda`.
In the [CloudInitConfig](cloudinitconfig.md)'s `userData`:

```yaml
fs_setup:
  - device: /dev/disk/by-id/pvekit-data
    partition: none
    filesystem: ext4
mounts:
  - [/dev/disk/by-id/pvekit-data, /var/lib/data, ext4, "defaults,nofail"]
```

This was tested with Ubuntu 24.04, Debian 13, Rocky Linux 9 and 10, Fedora 45 and openSUSE Leap 16.1.

Changes are for new VMs, and make the existing ones [outdated](#disruption). The disks don't count in `limits`, and the
node's `ephemeral-storage` in Kubernetes is still only that of the disk with `/var/lib/kubelet`.

#### PCI devices

Each VM can get devices of its Proxmox node for itself, such as a GPU or a network card:

```yaml
spec:
  replicas: 2
  vm:
    memory: 32Gi
    cpuType: host
    pciDevices:
      - mapping: gpu
  kubernetes:
    labels:
      example.com/gpu: "true"
    taints:
      - {key: example.com/gpu, value: "true", effect: NoSchedule}
```

`mapping` is the name of a [resource mapping](https://pve.proxmox.com/pve-docs/chapter-qm.html#resource_mapping)
for PCI devices: one name for the same kind of device on several Proxmox nodes. Make it under *Datacenter* → *Resource
Mappings*. A VM gets one device of the mapping. List a mapping twice for two.

**Before you use it:**

- Passing a device through must work on the Proxmox nodes: with an IOMMU, and with the device in a group of its own.
- The operator's user needs a grant on the mapping:

  ```bash
  pveum acl modify /mapping/pci/gpu --users proxmox-operator@pve --roles PVEMappingUser
  ```

- The template decides about the machine type and UEFI. With the machine type `q35`, the device is a PCI Express one.
- The VM needs the device's driver, and Kubernetes a device plugin to offer a GPU to pods. Both are up to you.

**Where the VMs go:** only to Proxmox nodes that have a free device. The operator counts what its own VMs have, also
those that are powered off. When there is none left, no VM is created, and the condition `Ready` says so for each Proxmox
node. The operator doesn't know which devices other VMs use. If a new VM can't start, for example because another one has its
device, the operator deletes it and creates one on another Proxmox node. When no other node has a free device, it goes on
trying for 10 minutes, as for [any new VM](#how-a-vm-is-created-and-deleted).

**Replacing a VM:** if a device is free, the new VM comes first, as [always](#replacing-them). Otherwise the old one goes
first, and the pool has one VM less meanwhile. An old VM stays if its pods have no room on other nodes, so a pod that
needs the only GPU has to go before.

**With [`scaling.pendingPods`](#scaling),** say in [`kubernetes.extendedResources`](#extended-resources) what the device
plugin will offer, so that the pool grows for pods that ask for a GPU.

VMs with such a device can't move to another Proxmox node while they run. Virtual GPUs (`mdev`) and USB devices aren't
supported.

Changes are for new VMs, and make the existing ones [outdated](#disruption).

#### CPU type

Set one, here or in the template. Without either, Proxmox gives the VM a basic CPU model without SSE4.2, POPCNT, AES and AVX2. Much
of today's software doesn't run on it, and stops with `Illegal instruction` or a similar error, although the node is `Ready`. The
operator warns with the event `NoCPUType`.

- `x86-64-v2-AES` runs on nearly every server of the last ten years, and VMs can move between Proxmox nodes with different CPUs.
- `host` has all features of the Proxmox node's CPU. Choose it when your nodes have the same CPU.

A change counts for new VMs. To replace the existing ones, see [`disruption.outdated`](#disruption).

### `placement`

`nodes` lists the Proxmox nodes VMs may run on; empty means any node the operator can
see. Each node in the list must exist (`NodeNotFound` otherwise). New VMs go to the
online node with the fewest VMs of this pool, and among those to the one with the most
free memory; `strategy` changes that. A node where creating a VM of this pool failed in the last
30 minutes is only used when there is no other, unless Proxmox was only busy (a lock was taken).
The template is cloned from that node when it has one, otherwise across nodes (see [CloudInitConfig → template](cloudinitconfig.md#template-required)).

`weights` prefer some of these nodes over others:

```yaml
placement:
  nodes: [pve1, pve2, pve3]
  weights:
    pve1: 3   # about three times as many VMs as pve2
    pve3: 0   # only when no other node can be used
```

- A weight is a number from 0 to 100. Nodes without one have the weight 1.
- The next VM goes to the node that has the fewest VMs of this pool for its weight. When two are
  equal, the one with more free memory gets it.
- A node with the weight 0 is used when the others are offline, or when creating a VM on them
  failed in the last 30 minutes, or when they have no room.
- They don't allow a node that `nodes` leaves out. Each node must exist (`NodeNotFound`
  otherwise), so take a node out of `weights` too when you remove it from Proxmox.
- They only affect new VMs. The ones that exist stay where they are.

`strategy` says which of the Proxmox nodes that can take a new VM gets it:

| Strategy | A new VM goes to the node with | Use it to |
|---|---|---|
| `Spread` (default) | the fewest VMs of this pool, then the most free memory | lose as few VMs as possible with a Proxmox node |
| `Pack` | the most VMs of this pool, while the memory of a new one fits | keep other Proxmox nodes free |
| `MostFreeMemory` | the most memory left | even out memory |
| `MostFreeCPU` | the most cores left | even out CPU load |

- The strategies choose among the nodes that `nodes`, `minFreeMemory` and `maxVMsPerNode` leave. A
  node where creating a VM of the pool failed lately comes last with all of them.
- `Pack` always checks that the memory of a new VM fits, also without `minFreeMemory`. When the pool
  shrinks, VMs on the Proxmox node with the fewest go first.
- `MostFreeMemory` counts memory as `minFreeMemory` does. `MostFreeCPU` goes by the load that Proxmox
  reports at that moment, and VMs that aren't up yet count with all of their cores.
- With `weights`, `Pack` fills the nodes with the highest weight first. The other two multiply what
  is left by the weight.
- They only affect new VMs, and which ones go when `replicas` is lowered. Running VMs aren't moved.

`minFreeMemory` keeps memory free on the Proxmox nodes:

```yaml
placement:
  minFreeMemory: 8Gi   # what must be left on a node after a new VM got its memory
```

- Nodes with less aren't used for new VMs. `0` only makes sure that the VM fits. Without the
  field, memory isn't checked, so you can give VMs more than a node has.
- What a node uses is what Proxmox reports, with all of its VMs and containers. For the operator's
  own VMs, the memory they were given counts, also while they don't use it yet.
- It doesn't move or delete VMs when a node gets full later.

`maxVMsPerNode` limits how many VMs of the pool run on one Proxmox node, so that the loss of one
takes only a known part of the pool:

```yaml
placement:
  maxVMsPerNode: 2
```

- It is a hard limit, also for nodes with a high weight. With three Proxmox nodes, this pool never
  has more than 6 VMs, and only 4 while one of the nodes is offline.
- A VM that is being deleted counts until it is gone.
- Scaling for pending pods adds no more VMs than this allows, and another pool can take the pods.
- Lowering it, or moving VMs by hand, doesn't delete any.

A node where Proxmox doesn't offer the CloudInitConfig's `storage` or `isoStorage` is never used.

When no node can take another VM, `Ready` is `False` with the reason `LimitReached`, and the message
says why for each node. The operator goes on when there is room again.

### `kubernetes`

The role, labels and taints of the nodes the VMs register as, applied when a
[HostConfig](hostconfig.md#joining-the-cluster) joins them.

`role` is what `kubectl get nodes` shows under ROLES:

| `role` | Label on the nodes | ROLES |
|---|---|---|
| not set | `node-role.kubernetes.io/worker` | `worker` |
| `gpu` | `node-role.kubernetes.io/gpu` | `gpu` |
| `""` | none | `<none>` |

Changing it also changes the nodes the pool has, without new VMs. The operator sets the role
right after a node has joined, because Kubernetes doesn't let a node give itself one. So don't
put `node-role.kubernetes.io/…` under `labels`: the kubelet wouldn't start. `control-plane` and
`master` are refused, because they attract pods meant for control plane nodes. Roles that you
give a node yourself stay. With `labelNodes: false` nodes get no role.

Every node also gets these labels of the operator:

| Label | Value | Example |
|---|---|---|
| `pvekit.dev/vmnodepool` | the VMNodePool's name | `workers` |
| `pvekit.dev/proxmox-node` | the Proxmox node the VM runs on | `pve1` |
| `pvekit.dev/vmid` | the VM's ID in Proxmox | `112` |
| `pvekit.dev/cloudinitconfig` | the VMNodePool's CloudInitConfig | `ubuntu` |
| `pvekit.dev/cpu` | the VM's cores | `4` |
| `pvekit.dev/memory` | the VM's memory in MiB | `8192` |

They are there from the start, so the first pod is already placed by them. The operator also
corrects them later, for example when a VM moves to another Proxmox node. It does so within the
[`resyncPeriod`](../reference/configuration.md#helm-values), and not at all with
`labelNodes: false`. Don't set these labels yourself: the operator's values win.

Annotations show what a node's VM was built from. They are for people and tools; pods can't be
placed by them:

| Annotation | Value | Example |
|---|---|---|
| `pvekit.dev/template` | the name and VMID of the template it was cloned from | `ubuntu-2404 (9000)` |
| `pvekit.dev/config-hash` | a hash of the configuration it was created with | `3f9a1c07be52` |
| `pvekit.dev/created-by` | the version of the operator that created it | `v1.2.3` |

The annotations appear right after a node has joined. The operator records
the values in the VM's description in Proxmox when it creates the VM, so VMs of earlier versions
don't have them. The hash is keyed with the
[Secret `proxmox-operator-hash-key`](hostconfig.md#how-a-run-works): with a new key, new VMs get
another hash for the same configuration.

#### Outdated VMs

A change of the configuration only reaches VMs that are created afterwards. The status says which
VMs are older than it:

```console
$ kubectl get vmnodepools -o wide
NAME      CONFIG   REPLICAS   VMS   READY   OUTDATED   AGE
workers   ubuntu   3          3     3       2          12d
```

`status.vms[].outdated` has the reason:

| Reason | What has changed |
|---|---|
| `Configuration` | `vm` or the sizes of the VMNodePool; or the template's name or VMID, the storage, networks, user, SSH keys, `userData` or `installGuestAgent` of the CloudInitConfig |
| `Template` | the template it was cloned from is gone, has another name now, or was built again by a [VMTemplate](vmtemplate.md) |
| `Versions` | its Kubernetes node has another version of Kubernetes or containerd than [`kubeadmJoin.versions`](hostconfig.md#versions) or the [`version`](hostconfig.md#k3sjoin) of `k3sJoin` or `rke2Join` in the HostConfig sets |
| `Requested` | nothing: the annotation [`pvekit.dev/replace`](#replacing-one-vm) names the VM. It isn't counted in `OUTDATED` |
| `Maintenance` | nothing: its Proxmox node [is to be emptied](#emptying-a-proxmox-node). It isn't counted in `OUTDATED` |

- **Not counted:** `replicas`, `placement`, names, labels, taints, Proxmox tags and the ISO
  storage. They don't make another VM.
- **Not noticed:** a template that you changed in place, with the same name and VMID.
- **Versions:** without `kubeadmJoin.versions`, no node is outdated by its versions. With
  `kubernetes: Cluster`, nodes only become outdated when the API server's version has stayed the
  same for 10 minutes, because it changes back and forth while a control plane is upgraded.
  `status.nodeVersions` has the versions that new nodes get, and since when. Newer VMs aren't
  outdated by them, so a node that comes up with another version isn't replaced over and over.
  VMs created in those 10 minutes can be: they may have got the version from before.
- **Not known:** VMs of operator versions that didn't record it yet.

##### Replacing them

By default, outdated VMs stay. With `disruption.outdated: Replace`, the operator replaces them, one
at a time:

1. It creates one VM more than the pool should have, and waits until its Kubernetes node has been
   Ready for a minute.
2. It cordons the node of the oldest outdated VM and evicts its pods.
3. When the pods are gone, it deletes the VM and goes on with the next one.

A pod with an `emptyDir` volume, for example for `/tmp`, keeps its VM, because what is in the volume
would be lost. `disruption.deleteEmptyDirData: true` lets such pods go. While no outdated VM can be
emptied because of its pods, no new VM is created either. One that is there already, but runs no
pods, is deleted again when no outdated VM could go for longer than `drainTimeout`. The condition
`ReplacingOutdated` names the pod and the reason.

To do that only at night, close the day with a budget:

```yaml
disruption:
  outdated: Replace
  budgets:
    - nodes: "0"
      reasons: [Outdated]
      schedule: "0 6 * * *"        # from 6:00 to 22:00, none is replaced
      duration: 16h
      timeZone: Europe/Madrid
```

- **A configuration that doesn't work costs one VM, not the pool.** While a new VM isn't Ready, no
  old one goes.
- **`limits` must allow one VM more.** Otherwise nothing is replaced.
- **These nodes stay:** those that are cordoned by somebody else or have a pod that can't leave,
  for the same reasons as [underused nodes](#underused-nodes): the annotation
  `pvekit.dev/do-not-disrupt`, a PodDisruptionBudget, data on the node, or no room elsewhere. Pods
  with rules about other pods are moved here, though, if some other node takes them. No new VM is created for a node whose pods
  couldn't run on it either, for example because their volume is tied to the old node.
- **Pods that are moved go to up-to-date nodes, if these have room.** The outdated nodes get the
  taint `pvekit.dev/outdated` with the effect `PreferNoSchedule` until then. It doesn't move pods
  and doesn't keep any from starting there.
- **Pods aren't forced.** If they haven't left within `drainTimeout`, the node takes pods again,
  and the operator tries again later, after a longer pause each time.
- **With `vmNames`,** the old VM goes first, because the new one gets its name. The pool has one VM
  less meanwhile.
- **With [`pciDevices`](#pci-devices),** it's the same when no device is free.
- **With `scaling.pendingPods`,** pods that wait for a VM come first, and an outdated node that is
  empty goes without a new VM.
- **When `replicas` is lowered,** outdated VMs go first.

The condition `ReplacingOutdated` says how far it is, and what it waits for.

##### Replacing one VM

To replace a particular VM, for example a slow one or one on the wrong Proxmox node, name it in an annotation of the
VMNodePool, with commas between several:

```bash
kubectl annotate vmnodepool workers pvekit.dev/replace=workers-7xk2p
```

It is replaced in the steps above, also when `disruption.outdated` is `Keep`. The operator takes the name off the
annotation once the VM is being deleted. Until then, you can take it back:

```bash
kubectl annotate vmnodepool workers pvekit.dev/replace-
```

- **What is different:** `disruption.budgets` don't apply, since you decide when. A node that you have cordoned is
  replaced as well.
- **What isn't:** the node stays while it, or a pod on it, is protected by `pvekit.dev/do-not-disrupt`, and while its
  pods can't leave. `limits` must allow one VM more.
- **A VM that doesn't work can be replaced too.** While its Kubernetes node isn't `Ready`, its pods can't leave, so the operator
  deletes the VM as soon as the new one is up. PodDisruptionBudgets and data in `emptyDir` volumes don't hold it, but
  `pvekit.dev/do-not-disrupt` does.
- **The new VM can land on the same Proxmox node.** `placement` decides that as usual.
- **To remove the VM without a new one,** lower `replicas` in the same step. Named VMs go first:

    ```bash
    kubectl patch vmnodepool workers --type merge \
      -p '{"metadata":{"annotations":{"pvekit.dev/replace":"workers-7xk2p"}},"spec":{"replicas":2}}'
    ```

- **Don't put the annotation in Git.** A tool such as Argo CD would set it again and again, and a VM with a name from
  `vmNames` would be replaced each time.

#### Everything known about a VM

Where to find each value, and whether you can use it in a name:

| Value | In a name | On the Kubernetes node | In `status.vms` | Changes later |
|---|---|---|---|---|
| name | | the node's name | `name` | no |
| VMID | `{vmid}` | label `pvekit.dev/vmid` | `vmid` | no |
| Proxmox node | `{proxmoxNode}` | label `pvekit.dev/proxmox-node` | `node` | when the VM moves |
| node pool | `{pool}` | label `pvekit.dev/vmnodepool` | | no |
| CloudInitConfig | `{config}` | label `pvekit.dev/cloudinitconfig` | | when the pool gets another one |
| cores | `{cpu}` | label `pvekit.dev/cpu` | | when changed in Proxmox |
| memory in MiB | `{memory}` | label `pvekit.dev/memory` | | when changed in Proxmox |
| IP addresses | `{ip}`, the first one | `status.addresses` | `addresses` | with DHCP, or [from a range](cloudinitconfig.md#static-addresses) |
| role | | label `node-role.kubernetes.io/<role>` | | with `kubernetes.role` |
| template | | annotation `pvekit.dev/template` | | no |
| configuration hash | | annotation `pvekit.dev/config-hash` | | no |
| outdated, and why | | | `outdated` | when the configuration changes |
| operator version that created it | | annotation `pvekit.dev/created-by` | | no |
| phase, and why | | | `phase`, `message` | yes |
| created, last started | | | `createdAt`, `startedAt` | `startedAt` |

`kubectl get vmnodepool workers -o yaml` shows `status.vms`.

To spread an application over the Proxmox nodes, so that it survives the loss of one:

```yaml
topologySpreadConstraints:
  - maxSkew: 1
    topologyKey: pvekit.dev/proxmox-node
    whenUnsatisfiable: ScheduleAnyway
    labelSelector:
      matchLabels:
        app: web
```

To run a pod only on VMs with at least 4 cores:

```yaml
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
        - matchExpressions:
            - key: pvekit.dev/cpu
              operator: Gt
              values: ["3"]
```

The operator doesn't set `topology.kubernetes.io/zone`, because some storage drivers tie
volumes to a zone.

#### Extended resources

`extendedResources` says what every node of the pool will offer to pods once a device plugin runs on it, such as a GPU
from [`vm.pciDevices`](#pci-devices):

```yaml
spec:
  kubernetes:
    extendedResources:
      nvidia.com/gpu: 1
```

The operator only counts on it. Offering it is up to the device plugin, which usually is a DaemonSet that must
tolerate the pool's taints.

- **With [`scaling.pendingPods`](#scaling),** the pool grows for pods that ask for a GPU, also when it has no node. Without this field,
  the operator only knows what the pool's nodes have offered so far.
- **A device plugin starts some time after its node is Ready.** Until the node offers all of this, pods wait for it without another
  VM, the node doesn't go as an empty one, and no other outdated VM is replaced.
- **When it doesn't come,** within an hour after the VM's creation (twice the Helm value `vmReadyTimeout`), the condition
  `ScalingForPendingPods` names the node, and the pool gets no more VMs for pods if another pool fits.

A change is about new and existing nodes, and makes no VM outdated.

### `disruption`

`consolidateAfter` (default `5m`) is how long a node must run nothing before its VM is deleted,
in pools with [`scaling.pendingPods`](#scaling); see [Empty nodes](#empty-nodes). `Never` turns
that off. Durations combine `h`, `m` and `s`: `1h30m`, `90s`.

`consolidationPolicy` is which nodes go:

| Value | Meaning |
|---|---|
| `WhenEmpty` (default) | nodes that run nothing |
| `WhenEmptyOrUnderutilized` | also nodes whose pods all have room on other nodes; see [Underused nodes](#underused-nodes) |

`outdated` is what happens to VMs that were built from an older configuration or template: `Keep`
(default) or `Replace`; see [Outdated VMs](#outdated-vms).

`deleteEmptyDirData` (default `false`) also lets pods with `emptyDir` volumes be moved off underused
and outdated nodes. What is in these volumes is lost then. Many programs keep only temporary files there, but
check yours first.

`budgets` limit how many VMs the operator may take away at the same time, and when:

```yaml
disruption:
  consolidateAfter: 10m
  budgets:
    - nodes: "2"                    # never more than 2 at once
    - nodes: "0"                    # none during working hours
      schedule: "0 8 * * mon-fri"
      duration: 10h
      timeZone: Europe/Madrid
```

| Field | Default | Meaning |
|---|---|---|
| `nodes` | required | how many VMs may go at the same time: a number, or a percentage of the pool's VMs, rounded up. `"0"` keeps them all |
| `schedule` | always | when the budget begins to hold, as in a CronJob: minute, hour, day, month, weekday |
| `duration` | | how long it holds from then on, in hours and minutes; required with `schedule` |
| `timeZone` | `UTC` | the time zone of the schedule, with its daylight saving time |
| `reasons` | all | what the budget is about: `Empty`, `Underutilized` or `Outdated` nodes |

- Of the budgets that hold at the moment, the strictest counts. Without any, all empty nodes may
  go at once. Underused and outdated ones always go one at a time.
- To allow removals only at night, let a budget with `nodes: "0"` hold during the day.
- A node that waits to be removed when a budget begins to hold is used again. A VM that is
  being deleted already goes.
- They don't apply to what you ask for yourself: fewer `replicas`, deleting the pool, or turning
  `pendingPods` off. Nor to failed VMs that are replaced.
- The condition `ScalingForPendingPods` says how many empty nodes the budgets keep.
- With a schedule or time zone that doesn't exist, `Ready` is `False` with the reason
  `InvalidSpec`: the pool then neither removes empty nodes nor creates VMs until you correct it.

### `failover`

Replaces the VMs of a Proxmox node that is offline. Off unless you set it; see [Proxmox nodes that fail](#proxmox-nodes-that-fail).

### `repair`

Restarts and replaces VMs that stay unhealthy. Off unless you set it; see [Unhealthy VMs](#unhealthy-vms).

| Field | Default | Meaning |
|---|---|---|
| `after` | `10m` | how long a VM must be unhealthy before it is restarted, and how long the restart has to help. At least `1m` |
| `maxUnhealthy` | `40%` | how many VMs may be unhealthy at the same time for one to be repaired: a number, or a percentage of the pool's VMs, rounded up |

## Scaling for pending pods

New to this? [Let nodes follow the load](../guides/scale-with-the-load.md) goes through it step by step.

With [`scaling.pendingPods`](#scaling), the operator watches for pods the scheduler can't place
(`PodScheduled=False`, reason `Unschedulable`). When one has waited for 10 seconds, it checks
whether a new VM of a pool would take it:

- the pod tolerates the pool's taints;
- its node selector and required node affinity match the labels of the pool's nodes, their role
  included. This also works while the pool has no node yet. Labels that somebody else puts on
  the nodes don't count, because a new one doesn't have them: set them in `kubernetes.labels`;
- its volumes aren't tied to another node. A claim that isn't bound yet counts when its
  StorageClass has `volumeBindingMode: WaitForFirstConsumer`, a provisioner, and either no
  `allowedTopologies` or ones that match the labels of the pool's nodes;
- its requests fit on one VM, next to the DaemonSets that run there. What a VM offers is known
  from the pool's nodes, and kept in `status.nodeOffer` and `status.sizeOffers` when they are gone. Before the first
  one, it's estimated on the low side: about 10% and 100 MiB of the memory are left out.
  VMs of the same size can differ by a few KiB of memory, so the operator counts on the smallest.

Pods with a required anti-affinity over `kubernetes.io/hostname`, such as replicas that must never share a
node, each count on a VM of their own.

Pods with a topology spread constraint over `kubernetes.io/hostname` and `DoNotSchedule` get as many
VMs as the scheduler needs to keep to `maxSkew`. Two things about these constraints often surprise:

- With no other node, one VM can take all the pods, because no node is ahead of another one. Set
  `minDomains` when you want several.
- The scheduler counts every node that the pod's node selector and affinity allow, also those whose
  taints keep the pod off, such as control plane nodes. They never get one of the pods, so with
  `maxSkew: 1` each pod then needs a VM of its own. Select the pool's nodes, or set
  `nodeTaintsPolicy: Honor`.

Pods with a required pod affinity over `kubernetes.io/hostname` get a VM together with the pods they
must run next to, on a pool whose VMs have room for all of them. A new VM only helps when one of those
waits too, or belongs to a DaemonSet that runs on the pool's nodes. When none runs anywhere, pods
that match their own rule, such as replicas that must share a node, begin on a new VM together.
Those that no longer fit on it wait, because the rule keeps them off every other node.

Then it packs the pods onto as few VMs as possible, counts the VMs that are still on their way,
and adds the rest within `limits`. A VM whose node has been `NotReady` for 5 minutes no longer
counts as on its way, so that its pods get another one. When several pools fit, the one with the smallest VMs
gets the pod. When Proxmox has no room for a VM of that pool, [another one](#when-there-is-no-room)
takes over.

**No VM is added** for a pod when the operator can't tell that it would help:

- with required pod affinity or anti-affinity over anything but `kubernetes.io/hostname` or with a
  `namespaceSelector`, topology spread with `DoNotSchedule` over anything but `kubernetes.io/hostname`, host ports or
  resource claims;
- with a claim that isn't bound for another reason. A new node doesn't help when its StorageClass
  has `volumeBindingMode: Immediate`, or `kubernetes.io/no-provisioner` as its provisioner;
- when it selects nodes by host name, `pvekit.dev/proxmox-node` or `pvekit.dev/vmid`;
- with required pod affinity, when the pods it must run next to are on other nodes, or when it also has a
  topology spread constraint with `DoNotSchedule`;
- when there is room for it on a node of the pool already: the scheduler then has another
  reason, and one more VM of the same kind wouldn't change it.

When a VM was added for a pod, and the pod still has no place, the next one for it comes after 5
minutes at the earliest, then 10, 20, and so on up to 4 hours. So a reason the operator doesn't
know, such as a taint that something else puts on the nodes, doesn't fill your Proxmox.

An event on the pod says why (`kubectl describe pod`), and so does the condition
`ScalingForPendingPods` of the VMNodePool.

The operator can't tell whether a StorageClass has space left on a new node, or whether its
driver runs there: when the driver is a DaemonSet, it must tolerate the pool's taints.

How long it takes depends on your storage and on the HostConfig: a VM is cloned, boots, is
configured and joins. VMs that come up while a HostConfig configures others get
[a run of their own](hostconfig.md#timeout).

### Several sizes

With one size, a pool either wastes memory on small pods or can't run large ones. With `scaling.sizes`, the
operator chooses:

```yaml
spec:
  replicas: 0
  limits:
    maxVMs: 6
    cores: 24            # for all VMs together
    memory: 48Gi
  vm:
    cores: 2
    memory: 4Gi
  scaling:
    pendingPods: true
    sizes:               # besides the one in vm
      - cores: 4
        memory: 8Gi
      - cores: 8
        memory: 16Gi
```

For all waiting pods together, it takes the VMs that need the least memory and cores in total. Many small pods
may share a large VM, because each VM also needs something for its system, and a single small pod gets a small one.
With equal plans, it takes the one with fewer VMs.

- `limits` hold for all sizes together. When they leave some pods without a VM, the plan that serves the most
  pods wins.
- When no Proxmox node has room for a size at the moment, the others are used where they fit. A pod that needs
  that size waits. It doesn't go to another pool, because this one still has room for smaller VMs.
- `status.plannedVMs` shows the VMs that aren't created yet. Until then, the plan follows the pods.
- Existing VMs keep their size. A large one that is hardly used isn't replaced by a smaller one, but it does go
  when its pods have [room elsewhere](#underused-nodes).
- All sizes share the pool's other settings, such as `diskSize`, labels and taints.

The labels `pvekit.dev/cpu` and `pvekit.dev/memory` of each node have its own size, so a pod can ask for
[a minimum](#everything-known-about-a-vm).

### When there is no room

When no Proxmox node can take another VM of a pool, because of
[`placement`](#placement) or because its Proxmox nodes are offline, the pool has the condition
`OutOfRoom`, with the reason for each node. After a minute, its pending pods go to the next pool that
fits, such as one with larger VMs or on other Proxmox nodes.

- VMs of the first pool that are being created already keep the pods they have a place for. Only the
  others go elsewhere.
- Pods that fit no other pool wait until there is room.
- The operator looks for room about once a minute. When it is back, the pool gets new pods
  again. Pods that already get a VM of another pool stay with it, so there is no second VM for
  them. If that VM doesn't help within 30 minutes, the first pool takes them back.

You don't have to turn this on: it needs two pools with `pendingPods` that both take the pod. To keep a
pod on one pool, let it select that pool's label `pvekit.dev/vmnodepool`. Reaching a pool's `limits`
isn't a lack of room: once the pool has all the VMs it may have, other pools take the next pods anyway.

### When VMs fail

Pending pods also go to the next pool that fits when the VMs of the first one don't work:

- **VMs can't be created**, for example because the storage is full, three times in a row. After 30 minutes,
  the pool gets pods again, and with another failure they go elsewhere for the next 30 minutes. A change of
  its `spec` ends this at once.
- **A VM has no Kubernetes node** after twice the Helm value `vmReadyTimeout`, so an hour by default, and no
  newer VM of the pool has one. This lasts until it joins or is deleted. Its HostConfig says what is wrong. On
  storage so slow that VMs need longer, raise `vmReadyTimeout`.

When somebody deletes the Kubernetes node of a VM that had joined, for example with `kubectl delete node`, pending pods get
another VM after five minutes. The kubelet doesn't register again by itself: restart the VM to use it again, or
[replace it](#replacing-one-vm). In a k3s or RKE2 cluster, only the latter helps. With [`repair`](#unhealthy-vms), the operator does this for you.

`ScalingForPendingPods` then has the reason `VMsFail` and says what happened. Pods that fit no other pool stay,
and the operator keeps trying to create VMs for them, at most every 10 minutes.

### Empty nodes

When the pods are gone, so are the VMs: a pool with `pendingPods` that has more VMs than
`replicas` deletes those whose nodes have run nothing for `disruption.consolidateAfter`. With
`replicas: 0`, an idle pool has no VMs at all.

- **Nothing** means no pods except those of DaemonSets, static ones, and ones that have ended.
  The logs of ended pods go with the node.
- The operator first cordons the node, checks it once more some seconds later, and only then
  deletes the VM. If a pod has landed on it or needs it, the node is uncordoned and stays.
- `emptySince` in `status.vms` shows since when a node has been empty. The operator looks about
  once a minute, so a VM may go up to a minute or two later than `consolidateAfter`.

These nodes stay:

- nodes with the annotation `pvekit.dev/do-not-disrupt`, and nodes you cordoned yourself;
- all empty nodes of a pool while pods wait for a new VM of it;
- nodes that are `NotReady`, and VMs that never joined: their HostConfig says what's wrong;
- all of them with the Helm value `drainNodes: false`, or while no HostConfig joins the pool's VMs.

A short `consolidateAfter` saves more, but the next pod then waits for a new VM more often.
Choose it longer than the pauses between your jobs. Nodes that run a little stay, unless you also turn on the
removal of [underused nodes](#underused-nodes).

## Underused nodes

With `disruption.consolidationPolicy: WhenEmptyOrUnderutilized`, the operator also removes a node
when all of its pods have had room on other nodes for `consolidateAfter`. It cordons the node,
waits 10 seconds, checks again, and evicts the pods. Once the node is empty, its VM goes like that
of any [empty node](#empty-nodes). No VM is ever added for this, and only one node of a pool is
emptied at a time.

The pods may move to every node of the cluster that is Ready and takes them, by their requests,
node selector, required node affinity, tolerations and volumes. Pods without requests need no room
in this calculation, so set requests.

A moved pod is stopped before its replacement runs, as with `kubectl drain`. An application with
one replica is away for that moment: give it a second one and a PodDisruptionBudget, or protect it.

**A node stays** while one of its pods

- isn't managed by something that creates it again, such as a Deployment;
- belongs to a Job, which would start over. The node goes once the Job is done;
- has the annotation `pvekit.dev/do-not-disrupt`, or the node has it;
- is held by a PodDisruptionBudget;
- has a `hostPath` volume, a generic ephemeral volume, or an `emptyDir` volume without
  `deleteEmptyDirData`;
- has a rule the operator doesn't judge: required pod affinity or anti-affinity, topology spread
  with `DoNotSchedule`, host ports, resource claims, or a node selector with the node's name;
- tolerates cordoned nodes, for example with `tolerations: [{operator: Exists}]`, because it could
  come back at once;
- is younger than `consolidateAfter`.

**It stops**, and the node is used again, when the room is gone, a budget begins to hold, pods wait
for a VM of the pool, or the pods couldn't leave within the operator's `drainTimeout`. No pod is
ever killed for this. The same node is tried again after 5 minutes, and the time doubles with each
attempt, up to 4 hours. Pods that have moved stay where they are.

To see first what would happen, set the annotation `pvekit.dev/consolidation-dry-run: "true"` on
the VMNodePool. The condition `ScalingForPendingPods` then says which node would go next. It also
says why others stay:

```bash
kubectl get vmnodepool workers -o jsonpath='{.status.conditions[?(@.type=="ScalingForPendingPods")].message}'
```

## How a VM is created and deleted

To add a VM the operator:

1. picks a node and a VMID (the next free one, or the lowest free one in the operator's
   `vmidRange`, but none that a VMNodePool still has in its status), and records the VM in
   `status.vms` as `Creating`;
2. clones the template to the node pool's CloudInitConfig `storage`, into the
   operator's pool, with a description naming its owner;
3. sets cores, memory, CPU type, start-at-boot, `net0`, `vm.pciDevices` and tags, and removes the
   template's cloud-init drive;
4. grows the boot disk to `vm.diskSize`, and adds `vm.extraDisks`;
5. uploads the VM's cloud-init ISO and attaches it;
6. starts the VM, which is `Starting` until its QEMU guest agent answers;
7. reads the VM's addresses from the agent: the VM is `Ready` once the agent reports
   an address for `net0`. The addresses go to `status.vms[].addresses` and are
   refreshed on every check;
8. reads its public SSH host keys the same way, for `status.vms[].hostKeys`, so that
   [HostConfigs](hostconfig.md#ssh-required) connect to no other machine.

A VM whose agent hasn't answered 30 minutes after its last start (Helm value
`vmReadyTimeout`) is `Failed`, with a
hint in its message (is `qemu-guest-agent` installed? does the token have the agent
privilege?); it becomes `Ready` as soon as the agent answers. A `Ready` VM whose agent
stops answering, during a reboot for example, stays `Ready` with its last addresses.

You can reboot a VM whenever you like, from inside or in Proxmox: the operator knows it by its
VMID and description, not by its address. It starts a VM that is powered off again, within
`resyncPeriod`. The VM is then `Starting` until it's up, and HostConfigs don't configure it
again.

Slow storage only makes this take longer. The operator follows each Proxmox task to its
end before it starts the next step, and `message` in `status.vms` says which step it waits
for. When Proxmox or its storage is too busy to answer in time, or another task holds a lock,
it tries again without marking the VM `Failed`.

Creating and booting VMs also slows down everything else on the same storage. When that
matters, set the Helm value `maxNewVMs` to `1`.

At most three VMs of a node pool are created and booted at the same time (`maxNewVMs`). If a clone fails, the VM
is dropped, a `CreateFailed` event says why, and the node pool waits before trying again:
30 seconds, doubling up to 10 minutes, until a VM comes up.

A cloned VM that can't be set up or started, for example because its disk can't grow on a full storage, is `Failed`, and the
operator goes on trying. After 10 minutes the VM is deleted, as if its clone had failed. It has never run, so nothing
is lost. Only one goes at a time, because the space it frees may be what the others need.

To remove a VM the operator:

1. drains its Kubernetes node, if a HostConfig joined it: it cordons the node and evicts its
   pods, except those of DaemonSets, respecting PodDisruptionBudgets. After 10 minutes (Helm
   value `drainTimeout`) it goes on with pods left. It doesn't wait for a node that is
   `NotReady`;
2. shuts the VM down, so that it gives its address back to the DHCP server, and destroys it
   with its disks. A VM that still runs after a minute is powered off;
3. deletes its Node and its ISO. The VM stays in `status.vms` until the API server has answered. If Proxmox can't delete the ISO, the operator tries again for a day, and then its log
   names the file to delete by hand. After a restart it no longer knows of the file.

Evicting a pod deletes its `emptyDir` data, as `kubectl drain --delete-emptydir-data` does, and
a pod without a controller, such as a Deployment, isn't created again. Set `drainNodes: false`
to do all this yourself.

A pod that tolerates every taint, or `node.kubernetes.io/unschedulable`, can be put on the cordoned
node again. It is evicted once. If it comes back, the operator neither evicts it again nor waits for
it, and the pod stops when the VM does. Give applications only the tolerations they need.

When scaling down it removes failed VMs first, then VMs not ready yet, then the newest. To keep
a node for as long as there is another one to remove, for example while a long job runs on it,
annotate the node, or the pod:

```bash
kubectl annotate node workers-2hs8c pvekit.dev/do-not-disrupt=true
```

Any value except `false` counts. It only changes which VMs go: `replicas` is still met, and
deleting the node pool or draining isn't held up. It needs the Helm value `drainNodes`, which
gives the operator the permission to look at pods. Pods of DaemonSets, static pods and pods
that have ended don't protect a node.

A VM stopped by hand is started again. A VM deleted by hand in Proxmox is replaced.

## Unhealthy VMs

The operator always starts a VM again that is off. What it doesn't do by itself is touch a VM that runs but doesn't
work, as it could still hold data or be about to recover. With `repair`, it does:

```yaml
spec:
  repair:
    after: 10m
    maxUnhealthy: 40%
```

A VM is unhealthy while its Kubernetes node isn't `Ready`. A VM without a node is unhealthy when it is `Failed`, or when
its [HostConfig](hostconfig.md) joined it and somebody deleted the node. Then:

1. After 10 minutes, the VM is restarted. The guest gets a minute to shut down, then it is powered off.
2. When it is still unhealthy 10 minutes after that, it is deleted and the pool creates a new one. The same goes
   for a VM that breaks again within an hour, this time without another restart.

A VM that never came up isn't restarted but replaced: it would do the same again. When its successors fail as well,
up to 10 more minutes pass before each new one.

A VM whose node was deleted in a k3s or RKE2 cluster isn't restarted either, because its agent can't join a second time.

To avoid making things worse, the operator repairs one VM of a pool at a time, and none while

- more VMs are unhealthy than `maxUnhealthy` allows. The cause is then probably something they share, such as the network;
- another VM of the pool is starting or being deleted.

It never repairs a VM

- whose node is cordoned, by you or by the operator, or has the annotation `pvekit.dev/do-not-disrupt: "true"`. The
  annotation on a pod doesn't count here: on such a node, the pod doesn't work either;
- on a Proxmox node that is offline or doesn't answer. See [Proxmox nodes that fail](#proxmox-nodes-that-fail);
- that runs but never joined Kubernetes. Its [HostConfig](hostconfig.md) says what is wrong.

The operator looks at healthy VMs after a quarter of `after` at the latest, and at least a minute: with `10m`, a VM is restarted
10 to 12.5 minutes after its node broke.

`disruption.budgets` don't apply, as the VM is already gone for its pods. What is only on the VM's own disk, such as `emptyDir`
volumes, is lost when it is replaced.

The condition `RepairingVMs` says what the operator does or waits for. `unhealthySince` and `restartedAt` in
`status.vms` have the times, and each restart and replacement has an event and counts in the metric
`proxmox_operator_vm_repairs_total`. To look into a broken VM yourself first, cordon its node or
[pause](../operations.md#pausing) the pool.

## Emptying a Proxmox node

Before you update or shut down a Proxmox node, let the operator move its VMs away. Name the node in an annotation of all
VMNodePools, with commas between several:

```bash
kubectl annotate vmnodepool --all pvekit.dev/proxmox-maintenance=pve1
```

The pools then create no VMs on `pve1`, and replace those that are there, [one at a time](#replacing-them): a new VM comes up on another
Proxmox node, the pods move, and the old VM is deleted. Wait until every pool is done:

```bash
kubectl wait vmnodepool --all --for=jsonpath='{.status.emptiedProxmoxNodes}'=pve1 --timeout=2h
```

The value must be the same as in the annotation. Afterwards, take the annotation away:

```bash
kubectl annotate vmnodepool --all pvekit.dev/proxmox-maintenance-
```

The condition `EmptyingProxmoxNodes` says which VMs are left, and why if they can't go.

- **It is a request, like [replacing one VM](#replacing-one-vm):** it also works with `disruption.outdated: Keep`, and
  `disruption.budgets` don't apply. `pvekit.dev/do-not-disrupt`, PodDisruptionBudgets and `emptyDir` volumes hold a VM as they do there.
- **The other nodes need room.** VMs stay while `placement` or `limits` allow no VM elsewhere, for example with
  `placement.nodes: [pve1]`.
- **Only the VMs of VMNodePools move.** Others on the Proxmox node are up to you, and so is a [VMTemplate](vmtemplate.md) that is being
  built there.
- **Templates stay where they are.** If only `pve1` has the template, no pool can create VMs while it is off, and nothing can
  be replaced: put one on each node first.
- **A VMNodePool that you create later** needs the annotation as well.
- **The VMs don't move back** by themselves. New ones are spread over all nodes again.

## Proxmox nodes that fail

When a Proxmox node goes offline, the pool waits for it: its VMs count as before, so nothing takes their place. With `failover`,
other Proxmox nodes take over:

```yaml
spec:
  failover:
    after: 10m
    maxNodes: 1
```

A VM is lost when Proxmox says that its node is offline and its Kubernetes node isn't `Ready`. After 10 minutes, the pool creates
a new VM on another Proxmox node, within [`placement`](#placement) and `limits`. The old VM stays in
`status.vms` as `Deleting`, doesn't count any more, and is deleted when its Proxmox node is back.

The operator replaces no VM

- whose Kubernetes node is `Ready`: the VM still runs, and only the network between the Proxmox nodes is broken;
- while more Proxmox nodes with VMs of the pool are offline than `maxNodes`. The cause is then probably the network;
- that Proxmox HA manages, as it starts the VM elsewhere by itself;
- on a Proxmox node that is online but doesn't answer the API;
- while the pool can't create one in its place, for example because of `limits`, too little room, or no template on a node that is
  online. VMs are replaced one after the other, so the pool never gives up more than it gets.

Before you turn it on:

- What is on the VMs' own disks is lost for the pods, such as `emptyDir` volumes.
- The template must be on another node too, or on shared storage.
- With `vmNames`, a name is only free again once the old VM is deleted. When no name is left, the new VM gets a generated one.
- Kubernetes doesn't move the pods of a StatefulSet, or their volumes, while it can't know that the old VM is off. That
  protects your data. They move when the old VM is deleted, or when you
  [say that it is off](https://kubernetes.io/docs/concepts/cluster-administration/node-shutdown/#non-graceful-node-shutdown).
- A VM with `startOnBoot` starts with its Proxmox node and may join for a moment until it is deleted.

The condition `FailingOver` says what the operator did or waits for, and `lostSince` in `status.vms` since when. Each replaced VM
has an event and counts in the metric `proxmox_operator_vm_repairs_total`, with the action `failover`.

## Addresses that are taken

When the DHCP range contains an address that the cluster uses itself, a new VM can get it. Two machines then
answer for it, and whatever had it first is disturbed. With the Helm value `checkAddresses: true`, the operator
compares the first addresses of each new VM with those of `LoadBalancer` Services and of the cluster's nodes,
before a HostConfig touches it. If one is taken:

- the VM is powered off at once and becomes `Failed`. Its `message`, and the event `VMFailed`, say which address it
  is and what has it. `takenAddress` in `status.vms` has it too;
- ten minutes after its start, the VM is replaced. The DHCP server usually keeps the address reserved for the old
  one, so the new VM gets another.

This is a safety net, not a replacement for a correct DHCP range:

- the address is disturbed for some seconds, from the VM's boot until its guest agent answers;
- a VM that is up already isn't checked again, so choose the addresses of new Services outside the range;
- addresses the operator can't know aren't compared: `externalIPs` of Services, a virtual address of the control
  plane, and other machines on the network.

## Events

`kubectl describe vmnodepool <name>` shows what happened:

| Reason | Type | When |
|---|---|---|
| `Creating` | Normal | a clone started |
| `Started` | Normal | a VM was started |
| `Ready` | Normal | a VM is up; the message has its addresses |
| `ScalingUp` | Normal | VMs are added for pending pods |
| `HostKeysUnknown` | Normal | a VM's SSH host keys can't be read, so [HostConfigs accept any](hostconfig.md#ssh-required); the message says why |
| `ScalingDown` | Normal | a VM was picked for deletion |
| `Consolidating` | Normal | the pods of an underused node are being moved to others |
| `ConsolidationStopped` | Normal | such a node stays after all; the message says why |
| `ReplacingOutdated` | Normal | a step of replacing an outdated or [named](#replacing-one-vm) VM: a new one is created, the pods are being moved, or the VM is deleted |
| `ReplacingStopped` | Normal, Warning | a node whose VM was to be replaced stays for now, or `pvekit.dev/replace` names a VM that doesn't exist; the message says why |
| `FailingOver` | Warning | a VM of an [offline Proxmox node](#proxmox-nodes-that-fail) is replaced |
| `Repairing` | Warning | an [unhealthy VM](#unhealthy-vms) is restarted or replaced; the message says why |
| `Draining` | Normal | the pods of a VM's Kubernetes node are being evicted |
| `Deleted` | Normal | a VM is gone |
| `NodeDeleted` | Normal | the Kubernetes node of a VM that is gone was deleted |
| `NodeNotDeleted` | Warning | the operator may not delete it; delete it by hand |
| `Adopted` | Normal | a VM of the node pool was found in Proxmox but not in the status |
| `CreateFailed` | Warning | a clone failed; the message has Proxmox's error |
| `VMDisappeared` | Warning | a VM was deleted outside the operator |
| `VMFailed` | Warning | a VM became `Failed`; the message says why |
| `FirewallUpdated` | Normal | a running VM got new [firewall rules](cloudinitconfig.md#firewall), or ones that were changed in Proxmox were put back |
| `FirewallFailed` | Warning | the rules couldn't be set. The operator tries again every minute |
| `NoCPUType` | Warning | a new VM has Proxmox's basic CPU model; set a [CPU type](#cpu-type) |
| `ProxmoxError`, `ProxmoxNodeOffline` | Warning | Proxmox, or the node of some VMs, can't be reached |
| `VMOutsidePool` | Warning | a VM being deleted was moved out of the pool; delete it by hand |

A pending pod that gets no VM has an event of its own: `NoVMAdded`, with the reason. See it with
`kubectl describe pod`.

## VM phases

Each VM in `status.vms` has a phase:

| Phase | Meaning |
|---|---|
| `Creating` | being cloned and configured |
| `Starting` | started, booting, until its QEMU guest agent reports an address |
| `Joining` | running, joining Kubernetes (only when the config joins Kubernetes) |
| `Ready` | running, its guest agent reports an address, and its node is Ready when it joins Kubernetes |
| `Deleting` | being drained and deleted |
| `Failed` | a step failed, or the guest agent didn't answer within `vmReadyTimeout`; `message` says why, and the operator keeps trying |

## Status

```yaml
status:
  observedGeneration: 2
  replicas: 2
  readyReplicas: 2
  resources:
    cores: 4
    memory: 8Gi
  vms:
    - name: web-7xk2p
      vmid: 8001
      node: pve1
      phase: Ready
      addresses: [192.0.2.21, "2001:db8::21"]
      hostKeys: [ssh-ed25519 AAAAC3Nza...]
      createdAt: "2026-10-09T15:04:05Z"
    - name: web-q9d4m
      vmid: 8002
      node: pve2
      phase: Ready
      addresses: [192.0.2.22]
      hostKeys: [ssh-ed25519 AAAAC3Nza...]
      createdAt: "2026-10-09T15:04:07Z"
  conditions:
    - type: CloudInitConfigReady
      status: "True"
      reason: Ready
    - type: Ready
      status: "True"
      reason: Ready
```

`replicas` counts VMs in any phase, `readyReplicas` those in `Ready`. `resources` are
the pool's totals, which `limits` are checked against.

### Conditions

| Type | Status | Reason | Meaning |
|---|---|---|---|
| `CloudInitConfigReady` | True | `Ready` | the CloudInitConfig exists and is Ready |
| `CloudInitConfigReady` | False | `CloudInitConfigNotFound` | it doesn't exist |
| `CloudInitConfigReady` | False | `CloudInitConfigNotReady` | it isn't Ready; the message repeats its reason |
| `Ready` | True | `Ready` | every VM is Ready and the pool has all the VMs it should have |
| `Ready` | False | `CloudInitConfigNotFound`, `CloudInitConfigNotReady` | as above |
| `Ready` | False | `InvalidSpec` | `vm.memory` or `vm.diskSize` isn't a whole number of MiB, the size of an extra disk isn't a whole number of GiB, or memory is below 16Mi |
| `Ready` | False | `ProxmoxNodeOffline` | VMs are on a Proxmox node that is offline or doesn't answer. They wait for it, keep their phase and aren't replaced, unless [`failover`](#proxmox-nodes-that-fail) is set; the other VMs go on |
| `Ready` | False | `NodeNotFound` | a node in `placement.nodes` or `placement.weights` doesn't exist or the token can't see it |
| `Ready` | False | `Provisioning` | VMs are being created or deleted; the message counts the ready ones |
| `Ready` | False | `LimitReached` | a limit, no online node, or the backoff after a failure keeps the pool below `replicas` |
| `Ready` | False | `VMFailed` | a VM couldn't be created or a step failed; the message has the error |
| `Ready` | False | `Deleting` | the node pool is being deleted with its VMs |
| `Ready` | False | `Paused` | it is [paused](../operations.md#pausing); the rest of the message says how it is otherwise |
| `Ready` | Unknown | `ProxmoxError` | the API couldn't be reached; retried with backoff |
| `ScalingForPendingPods` | True | `Active` | the pool adds VMs for pending pods; the message says what is going on |
| `ScalingForPendingPods` | False | `LimitReached` | pending pods need more VMs than `limits` allow, or VMs can't be created now; the message says why |
| `ScalingForPendingPods` | False | `VMsFail` | VMs can't be created or don't join, so pods go to [other pools](#when-vms-fail) that fit; the message says why |
| `ScalingForPendingPods` | False | `NotAllowed` | the Helm value `scaleForPendingPods` is off |
| `ScalingForPendingPods` | False | `NotJoined` | no HostConfig joins the pool's VMs to Kubernetes, or it is paused |
| `ScalingForPendingPods` | Unknown | `ReadError` | pods or nodes couldn't be read; tried again |
| `OutOfRoom` | True | `NoRoom` | no Proxmox node can take another VM of the pool; the message says why for each |
| `ReplacingOutdated` | True | `Replacing` | a VM is being replaced; the message says how many are left |
| `ReplacingOutdated` | False | `Waiting` | the VMs to replace stay for now; the message says why |
| `ReplacingOutdated` | False | `UpToDate` | no VM is outdated |
| `ReplacingOutdated` | False | `NotAllowed` | draining nodes is turned off in the Helm values |
| `ReplacingOutdated` | Unknown | `ReadError` | nodes or pods couldn't be read |
| `FailingOver` | True | `FailedOver` | VMs of an offline Proxmox node were replaced; the old ones are deleted when it is back |
| `FailingOver` | False | `Waiting` | VMs of an offline Proxmox node stay for now; the message says why |
| `FailingOver` | False | `Healthy` | no Proxmox node with VMs of the pool is offline |
| `FailingOver` | Unknown | `ReadError` | nodes couldn't be read |
| `EmptyingProxmoxNodes` | True | `Emptying` | the pool has VMs on [Proxmox nodes under maintenance](#emptying-a-proxmox-node); the message says which, and why they stay |
| `EmptyingProxmoxNodes` | False | `Empty` | it has none there any more |
| `EmptyingProxmoxNodes` | False | `NodeNotFound` | the annotation names a Proxmox node that doesn't exist |
| `RepairingVMs` | True | `Repairing` | an unhealthy VM is being restarted or replaced |
| `RepairingVMs` | False | `Waiting` | unhealthy VMs stay for now; the message says why |
| `RepairingVMs` | False | `Healthy` | all VMs are healthy |
| `RepairingVMs` | Unknown | `ReadError` | nodes couldn't be read |
| `OutOfRoom` | True | `PodsElsewhere` | there is room again, and the pods that wait get VMs of the pools in the message |

`ScalingForPendingPods` only exists with `scaling.pendingPods`, `ReplacingOutdated` only with
`disruption.outdated: Replace` or while [a VM is to be replaced](#replacing-one-vm), `RepairingVMs` only with `repair`,
`FailingOver` only with `failover`, `EmptyingProxmoxNodes` only with the annotation `pvekit.dev/proxmox-maintenance`, and
`OutOfRoom` only while it is true.

A message names the first ten VMs at most and says how many more there are. `status.vms` has
the `message` of each VM.

## Validation

The API server rejects a VMNodePool when:

- its name isn't a DNS label of at most 57 characters;
- `cloudInitConfigRef.name` is empty;
- a name in `vmNames`, or `vmNamePrefix`, isn't a DNS label, or `vmNames` repeats one;
- `vmNameTemplate` has an unknown placeholder or none of `{random}`, `{vmid}` and `{ip}`, or is set
  together with `vmNamePrefix`;
- `replicas` is negative or above `limits.maxVMs`;
- `scaling.pendingPods` is `true` without `limits.maxVMs`;
- `vm.cores` or the `cores` of one of `scaling.sizes` is outside 1–512, or there are more than 10 sizes;
- `disruption.consolidateAfter` isn't a duration like `5m` or `Never`;
- `failover.after` isn't a duration of at least `1m`, or `failover.maxNodes` is less than 1;
- `repair.after` isn't a duration of at least `1m`, or `repair.maxUnhealthy` is neither a number nor a percentage;
- a budget in `disruption.budgets` has only one of `schedule` and `duration`, or a `timeZone`
  without them.

## Deleting a VMNodePool

Deleting a VMNodePool deletes its VMs first: the node pool's finalizer, `pvekit.dev/vms`, keeps
it until every VM is drained, powered off, destroyed with its disks and its ISO deleted. All
nodes are drained at the same time. VMs with disks on the same storage are destroyed one after
another, because Ceph can't list its disks while it removes one. If Proxmox refuses to destroy a
VM, the operator tries again, and logs an error once that has gone on for ten minutes; `message`
in `status.vms` says why. If Proxmox can't be reached, the node pool waits; to
give up on its VMs, delete them in Proxmox and remove the finalizer by hand. A
[paused](../operations.md#pausing) node pool keeps its VMs, and waits until it is resumed.
