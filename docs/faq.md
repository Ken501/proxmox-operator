# Frequently asked questions

**Can it damage VMs I made myself?**
Not with the [recommended token](getting-started/installation.md#1-create-the-proxmox-token): its token can only
change VMs in its own Proxmox pool, and it only deletes VMs whose description names your
cluster and one of its VMNodePools.

**What happens to my VMs if the operator stops, or I uninstall it?**
They keep running. Nothing is added, repaired or removed until it is back. Before you uninstall it for good,
delete the VMNodePools whose VMs you don't want to keep.

**Can the operator run in the cluster whose nodes it creates?**
Yes, that's the normal setup. The chart keeps its pod off the nodes of its own
VMNodePools, so you need at least one other node, which can be the control plane.

**Do I need Kubernetes nodes at all? I only want VMs.**
You need a cluster to run the operator in, but the VMs can be for anything. Use a
VMNodePool without a HostConfig.

**Can a HostConfig configure machines that aren't Proxmox VMs?**
Yes: any machine with SSH, Python 3 and passwordless sudo. The operator itself still needs
a Proxmox configuration to start.

**Why Ansible, and why in Jobs?**
Ansible already has modules for almost everything you'd do on a server, and many people
know it. A Job per run keeps SSH keys and long-running work out of the operator's own
process, and gives each run its own log.

**Does it work with k3s, RKE2, Talos or kOps?**
VMNodePools and playbooks do. Joining a cluster works with kubeadm, [k3s](concepts/hostconfig.md#k3sjoin) and
[RKE2](concepts/hostconfig.md#rke2join). For others, you can write a playbook that runs their installer. Talos needs
[research first](../ROADMAP.md#under-consideration), and kOps isn't planned.

**I made my own etcd certificates. Do my workers need them?**
Not to join: only the API server talks to etcd. If something on the workers connects to etcd
itself, copy them from a Secret with
[`files`](concepts/hostconfig.md#files) in a HostConfig.

**Can it create etcd or control plane nodes?**
No, only workers. The operator runs in the cluster, so the control plane must exist first.
See the [prerequisites](getting-started/installation.md#prerequisites).

**Can it work next to workers I manage myself?**
Yes. It leaves machines alone that it didn't create and that no HostConfig lists.

**How do I know which address a VM will get?**
You don't need to. The DHCP server picks it, or the operator does [from a range](concepts/cloudinitconfig.md#static-addresses), and the operator reads it from the VM. See
[`network`](concepts/cloudinitconfig.md#network).

**Can VMs have static addresses?**
Yes, from a range: see [static addresses](concepts/cloudinitconfig.md#static-addresses). Reservations in a DHCP server
don't work, since they need the VM's MAC address, which is new for every VM.

**Can VMs in one VMNodePool have different sizes?**
No. Create one VMNodePool per size; they can share a CloudInitConfig.

**I changed the CloudInitConfig. Why didn't my VMs change?**
Cloud-init runs on first boot only. See
[Upgrades](operations.md#upgrades) for replacing VMs, or use a HostConfig for settings that
should follow changes.

**Does it scale automatically?**
Yes, when you turn it on: a pool adds VMs for pods that don't fit anywhere, and removes them when they are
empty, down to zero. See [Let nodes follow the load](guides/scale-with-the-load.md).

**What must a pod have to run on the operator's nodes?**
Nothing special, unless the pool has taints: then the pod must tolerate them. To send a pod to one pool, let it
select one of the pool's labels, such as `pvekit.dev/vmnodepool: <pool>`. This also works while the pool has no node.

**Can I choose which Proxmox nodes get the VMs?**
Yes, with a list, weights, a strategy, and limits for memory and VMs per node. See
[`placement`](concepts/vmnodepool.md#placement).

**Is it a CNCF project?**
No. It follows practices the [CNCF](https://www.cncf.io) recommends, but it isn't part of or
endorsed by it.
