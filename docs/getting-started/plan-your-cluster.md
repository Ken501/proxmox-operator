# Plan your cluster

proxmox-operator creates **worker nodes** for a cluster that already exists. This page
explains what you manage, what the operator manages, and what your network must provide.

## Who manages what

| Part | Managed by |
|---|---|
| Proxmox VE, storage, networks, DHCP, DNS | you |
| etcd | you |
| Control plane nodes, the API server's load balancer, certificates | you |
| Cluster-wide software: network plugin, storage drivers, ingress | you |
| Special machines, such as a node with a GPU passed through | you, or a [HostConfig](../concepts/hostconfig.md) that lists them |
| Worker VMs: create, size, replace, delete | the operator, with a [VMNodePool](../concepts/vmnodepool.md) |
| Setting up workers and joining them | the operator, with a HostConfig |

```mermaid
flowchart TB
  subgraph you[You create and manage]
    E[(etcd)] --- CP[Control plane nodes<br/>API server, scheduler]
    CP --- OP[proxmox-operator<br/>runs here]
  end
  subgraph op[The operator creates and manages]
    W1[worker VM]
    W2[worker VM]
    W3[worker VM]
  end
  OP -->|creates VMs through Proxmox,<br/>joins them over SSH| op
```

Use whatever you like for your part: Terraform, Ansible, or kubeadm by hand. Keep those
files. The operator needs a working cluster to run in, so it can neither create nor
rescue the control plane.

The operator never touches machines it didn't create, unless you list them in a
HostConfig. It can share a cluster with workers you manage yourself.

## Where the operator runs

The operator must run on a node it doesn't manage, because workers come and go. The chart
keeps it off its own workers and runs two replicas, one active and one waiting, on the control
plane when there is room. With two or more control plane nodes, they are on different ones; see
[High availability](../operations.md#high-availability). To keep the operator and its Jobs on
the control plane in any case, which is best when you will retire your other workers, set this
Helm value:

```yaml
nodeSelector:
  node-role.kubernetes.io/control-plane: ""
```

Give the same thought to other software the cluster can't recover without, such as DNS and
a GitOps controller. Anything that only runs on workers stops when there are none.

The operator is small: it asks for 50m CPU and 64 MiB of memory. Each running HostConfig
also has one Ansible Job.

## Addresses

You don't choose or predict the workers' addresses:

1. each new VM gets its own MAC address and asks your **DHCP server** for an address;
2. the QEMU guest agent in the VM reports the address to Proxmox;
3. the operator reads it from there, shows it in the VMNodePool's status, and uses it to
   log in.

```bash
kubectl get vmnodepool workers -o jsonpath='{range .status.vms[*]}{.name}{"\t"}{.addresses}{"\n"}{end}'
```

The operator doesn't run a DHCP server or reserve addresses. Your network must provide:

| Requirement | Why |
|---|---|
| A DHCP server on the workers' VLAN | VMs have no address otherwise, and stay in `Starting` |
| More free addresses than workers | leave room for VMs that are being replaced. A VM that shuts down cleanly gives its address back; one that was powered off keeps it until the lease expires |
| A DHCP range that leaves out every static address | or a worker may take the address of a control plane node or load balancer |
| Routes and firewall rules from the pods to that VLAN, port 22 | the Jobs log in over SSH |
| Routes and firewall rules from that VLAN to the API server | the workers join there |
| No overlap with the cluster's pod and service ranges | traffic would go to the wrong place |

For example, with the network `192.0.2.0/24`:

| Range | Use |
|---|---|
| `192.0.2.1` – `192.0.2.99` | static: gateway, etcd, control plane, load balancer |
| `192.0.2.100` – `192.0.2.250` | DHCP: the workers |

Set the network in the CloudInitConfig:

```yaml
spec:
  network:
    bridge: vmbr0
    vlan: 20
```

### If an address changes

The operator notices within five minutes and follows it, without configuring the VM again.
Kubernetes identifies the node by its name, so it stays the same node. Some network plugins
only learn a node's new address when their pod on it restarts. A DHCP server normally
renews the address a VM has, so this is rare. A lease of a day or longer makes it rarer.

### Two VMs with the same address

Many Linux systems identify themselves to DHCP with `/etc/machine-id`, not the MAC address.
If the template has a machine ID, every clone has the same one, and may get the same
address. Cloud images are fine as long as the template was never started. For a template
made from a VM that ran, empty it before converting:

```bash
sudo cloud-init clean --machine-id --logs
sudo poweroff
```

## Replace workers you already have

You can move from workers you manage to a VMNodePool without downtime, if your
applications run more than one copy:

1. Make sure the operator runs on the control plane, not on a worker you'll retire.
2. Create a VMNodePool with one VM and a HostConfig that joins it, as in the
   [Tutorial](tutorial.md). Install what your old workers had that Kubernetes doesn't
   provide, such as an NFS or iSCSI client, with a playbook.
3. Move one unimportant application to the new node and check its network, storage and
   ingress.
4. Raise `replicas` until the new nodes can carry everything.
5. For each old worker, one at a time, drain it and check that everything runs elsewhere:

   ```bash
   kubectl drain <old worker> --ignore-daemonsets --delete-emptydir-data
   kubectl get pods -A --field-selector=status.phase!=Running,status.phase!=Succeeded
   ```

6. Delete its node, then shut the machine down. Keep it for a few days before deleting it.

   ```bash
   kubectl delete node <old worker>
   ```

Before draining, look for data that exists only on the old worker: `hostPath` and `local`
volumes don't move. `--delete-emptydir-data` deletes temporary data in `emptyDir` volumes.
Update anything that lists the workers' addresses, such as an external load balancer. The
new addresses can change whenever a VM is replaced, so point it at a stable address
instead.

> **Scaling down drains.** When you lower `replicas`, the operator moves the pods off a VM's
> node before it deletes the VM, for up to 10 minutes. It removes failed VMs, then VMs that
> aren't ready, then the newest.

## Next

[Prepare Proxmox](proxmox-setup.md), then [install the operator](installation.md).
