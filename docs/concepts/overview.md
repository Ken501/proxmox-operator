# How it works

The operator manages worker VMs. etcd, the control plane and the network, DHCP included,
are yours: see [Plan your cluster](../getting-started/plan-your-cluster.md).

## The three resources

| Resource | Answers | Karpenter counterpart |
|---|---|---|
| [CloudInitConfig](cloudinitconfig.md) | *How* is a VM built? Template, disk storage, network, cloud-init, joining Kubernetes. | `EC2NodeClass` (a NodeClass) |
| [VMNodePool](vmnodepool.md) | *How many* VMs, *how big*, *where*? Replicas, limits, size, placement, node labels and taints. | `NodePool` |
| [HostConfig](hostconfig.md) | *What runs on* a machine after it boots? Ansible playbooks over SSH, and joining the cluster with kubeadm. | none |

All are cluster-scoped. Many VMNodePools can share one CloudInitConfig, for example a
`small` and a `large` pool built the same way.

```mermaid
flowchart LR
  CIC[CloudInitConfig<br/>template, storage,<br/>network, cloud-init] --> VMC1[VMNodePool web<br/>replicas: 2]
  CIC --> VMC2[VMNodePool workers<br/>replicas: 1, limits]
  VMC1 --> VM1[VM web-7xk2p]
  VMC1 --> VM2[VM web-q9d4m]
  VMC2 --> VM3[VM workers-2hs8c<br/>Kubernetes node]
  HC[HostConfig workers<br/>playbooks, kubeadm join] -->|SSH| VM3
```

The rest of Karpenter's vocabulary maps like this:

| Karpenter | proxmox-operator |
|---|---|
| NodeClaim (one instance) | one entry in a VMNodePool's `status.vms`, and the VM in Proxmox |
| AMI | `CloudInitConfig.spec.template`, a Proxmox VM template |
| Subnets, security groups | `CloudInitConfig.spec.network`: bridge and VLAN |
| User data | `CloudInitConfig.spec.userData`, delivered as a cloud-init ISO |
| Instance types | none: each VMNodePool has one VM size; create several VMNodePools for several sizes |
| Zones | Proxmox nodes, `VMNodePool.spec.placement.nodes` |
| `limits` | `VMNodePool.spec.limits` |
| `disruption.consolidateAfter` | `VMNodePool.spec.disruption.consolidateAfter` |

## The controllers

**CloudInitConfig controller.** Resolves the template on every node it exists on,
checks that the disk storage accepts `images` and the ISO storage accepts `iso`, and
that `userData` is valid YAML. The result is the `Ready` condition and
`status.templates`.

**VMNodePool controller.** Waits for its CloudInitConfig to be Ready, checks the VM size
and placement, and then keeps the pool's VMs in line with the spec:

1. **Create** missing VMs up to `replicas`: pick a node, record the VM in the node pool's
   status, clone the template there, set CPU, memory, network and tags, grow the boot
   disk, upload a cloud-init ISO and attach it, start the VM, and wait for its QEMU
   guest agent to report its addresses.
2. **Follow** each VM through its [phases](vmnodepool.md#vm-phases) until it is Ready.
3. **Delete** VMs above the wanted number: power them off, destroy them with their
   disks, delete their ISOs. (Draining Kubernetes nodes first is planned.)
4. **Scale for pending pods** (planned; VMNodePools whose CloudInitConfig joins
   Kubernetes): add VMs for pods that can't be scheduled anywhere, within `limits`, and
   remove VMs that have been empty for `consolidateAfter`.

**HostConfig controller.** Works out which hosts are new or out of date, runs Ansible on
them in a Job, and records each host's result. See
[How a run works](hostconfig.md#how-a-run-works).

Each step checks Proxmox before acting, so a pass interrupted half-way, or an operator
restart, picks up where it was.

Proxmox isn't watched: besides reacting to Kubernetes changes, the controllers check
every object again every `resyncPeriod` (5 minutes by default).

## How VMs are tracked

Proxmox, not the VMNodePool's status, is the source of truth for which VMs exist. Every VM
the operator creates:

- is in the operator's **resource pool**, the only place its token can create or
  delete VMs;
- is named after its node pool, `<node pool>-<5 random characters>`;
- carries the Proxmox **tags** `pvekit`, the node pool's name and the CloudInitConfig's
  tags, which also make it easy to find in the web UI;
- has a **description** naming the Kubernetes cluster (the UID of its `kube-system`
  namespace) and the VMNodePool that own it.

If the status is lost (a restore, a deleted and recreated node pool), the operator finds
its VMs again from these and adopts them. It never touches a VM whose description
names another cluster or node pool, so several clusters can share a Proxmox pool.

One moment escapes Proxmox: while a clone runs, the new VM isn't in the pool yet and
the token can't see it. The operator records the VM's VMID in the node pool's status
*before* it starts the clone, and follows the clone through its task until the VM
appears. A VMID is never cloned twice.

## How cloud-init gets in

The Proxmox API can't upload cloud-init snippets, so the operator builds a small ISO
per VM with the NoCloud layout (`user-data` and `meta-data`, volume label `cidata`),
uploads it to the CloudInitConfig's `isoStorage` on the VM's node as
`pvekit-<vm>.iso`, and attaches it as the CD-ROM `ide2`, in place of the template's
own cloud-init drive. Without `network-config`, cloud-init configures DHCP on the first
interface. The ISO stays attached for the VM's life and is deleted with the VM.

## Safety

- **Least privilege.** The [Proxmox setup](../getting-started/proxmox-setup.md) limits
  the token to one pool, the templates, two storages and one network.
- **No self-harm.** The chart keeps the operator off the nodes it creates.
- **Limits.** A VMNodePool never grows past its `limits`, whatever is pending.
- **Leader election.** Only one replica of the operator acts at a time.
