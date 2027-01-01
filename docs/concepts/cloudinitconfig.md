# CloudInitConfig

A CloudInitConfig describes how VMs are built: the template they are cloned from,
where their disks and cloud-init data go, their network, what cloud-init does on first
boot, and whether they join Kubernetes. It holds no sizes or counts; those are in the
[VMNodePools](vmnodepool.md) that use it.

- **Scope:** cluster
- **Short name:** `cic` (`kubectl get cic`)
- **Field reference:** [API reference → CloudInitConfig](../reference/api.md#cloudinitconfig)

## Example

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: CloudInitConfig
metadata:
  name: ubuntu
spec:
  template:
    name: ubuntu-24.04
  storage: local-lvm
  isoStorage: operator-cloudinit
  network:
    bridge: vmbr0
    vlan: 20
    model: virtio
  user: ops
  sshAuthorizedKeys:
    - ssh-ed25519 AAAA... ops@example.com
  installGuestAgent: true
  userData: |
    #cloud-config
    timezone: UTC
    packages:
      - htop
  tags:
    - web
```

## Fields

### `template` (required)

The Proxmox VM template VMs are cloned from, by `name` or by `vmid` (exactly one). Make it
yourself, or let the operator build it with a [VMTemplate](vmtemplate.md) of that name.

Several templates may share a name, typically one per node when templates sit on
local storage. The operator clones the template on the node it placed the VM on; when
that node has none, it clones the first match across nodes, which Proxmox only allows
when the template's disks are on shared storage. `status.templates` lists every match:

```yaml
status:
  templates:
    - node: pve1
      vmid: 9000
    - node: pve2
      vmid: 9001
```

The token only sees templates it has a grant on (see
[the installation](../getting-started/installation.md#adding-templates-storages-or-vlans-later)); an existing template without one
reports `TemplateNotFound`.

The template must have cloud-init installed, one boot disk, and an empty machine ID, or
[several VMs may get the same address](../troubleshooting.md#vms-get-the-same-address). Its own cloud-init drive, if it has one,
is removed from each clone and replaced by the operator's ISO.

### `storage` (required)

The storage the VMs' disks are written to. It must allow the `images` content type and exist on every
node VMs may be placed on.

### `cloneMode`

How a VM gets its disk:

| | `Full` (default) | `Linked` |
|---|---|---|
| What Proxmox does | copies the template's disk | shares the template's data, and stores only what the VM changes |
| Creating a VM | takes as long as the copy, minutes on slow storage | almost no time |
| Space | the image, for each VM | the changes, which grow over time |
| Storage | any | the template's own, and one that can do it: Ceph RBD, LVM-thin, ZFS, or files, such as a directory or NFS. Not LVM or iSCSI |
| The template | can go once the VM is there | must stay for as long as the VM exists |

With `Linked`, `storage` must name the storage that every selected template is on. If it doesn't, or can't do linked
clones, the `Ready` condition says so with `TemplateNotUsable`, and no VMs are created.

- **All these VMs read the same data.** If the template's disk is damaged, so are they.
- **Templates stay longer.** A [VMTemplate](vmtemplate.md#use-a-newer-image) deletes a replaced template only when no VM
  uses it any more. [Replacing](vmnodepool.md#replacing-them) the outdated VMs frees it.
- **A change of `cloneMode`** is for new VMs, and doesn't make existing ones outdated.

### `isoStorage` (required)

The storage the operator uploads each VM's cloud-init ISO to, on the node the VM runs
on, as `pvekit-<vm name>.iso`. It must allow the `iso` content type. A dedicated
directory storage, as made in [the installation](../getting-started/installation.md#1-create-the-proxmox-token),
is best: the right to delete ISOs covers everything on their storage.

The ISO stays attached as the CD-ROM `ide2` for the VM's life and is deleted with the
VM. On a node-local storage, that keeps the VM from being live-migrated; use a shared
storage (NFS, CephFS) for the ISOs if you migrate VMs.

### `network`

The VM's first network interface, `net0`. It replaces the template's `net0`, with a
new MAC address, and gets its address from your DHCP server, or [from a range](#static-addresses). The operator reads the address from the QEMU
guest agent, and follows it when it changes. Keep the DHCP range apart from every static address, such as
those of the control plane and of `LoadBalancer` Services. The operator can
[notice when that went wrong](vmnodepool.md#addresses-that-are-taken).

| Field | Default | Meaning |
|---|---|---|
| `bridge` | `vmbr0` | Proxmox bridge |
| `vlan` | none (untagged) | VLAN tag, 1–4094 |
| `model` | `virtio` | NIC model: `virtio`, `e1000`, `e1000e`, `rtl8139` or `vmxnet3` |
| `mtu` | 1500, or what DHCP says | the largest packet, for example 9000. The bridge must allow it. Only with the model `virtio` |
| `ipv4` | none (DHCP) | [static addresses](#static-addresses) |

#### Static addresses

With `ipv4`, each VM gets an address from a range that you choose, and needs no DHCP server. That also helps when
a firewall must know the workers' addresses, or when many short-lived VMs use up the leases of a DHCP server:

```yaml
spec:
  network:
    bridge: vmbr0
    ipv4:
      addresses: ["192.0.2.100-192.0.2.150"]   # single addresses and ranges
      prefix: 24
      gateway: 192.0.2.1
      nameservers: ["192.0.2.53"]
```

The operator takes the first address that is free, and writes it to `assignedAddress` in the VMNodePool's `status.vms`
and to the VM's description in Proxmox. When the VM is gone, another can get it. To know what is free, the operator
looks at:

- the VMs of all VMNodePools, so several CloudInitConfigs can have the same range;
- the addresses of the cluster's nodes, and with the Helm value `checkAddresses: true` those of `LoadBalancer`
  Services;
- VMs in its Proxmox pool that no VMNodePool lists, for example after a restore. If one of them can't be read because
  its Proxmox node is offline, no VM gets an address until it can.

A VMNodePool that loses its status while a VM is being cloned can't see that VM until the clone is done, and
another VM may get its address meanwhile. The operator notices that before the VM's first start, and replaces it.

It can't see other machines, so **keep the range free of everything else**: leave it out of the DHCP range, and don't
put the control plane's virtual address in it. Two Kubernetes clusters shouldn't share one.

- **How many:** at least as many as the VMNodePools' VMs, and one more for each pool, since a VM that is replaced
  goes after the new one has come. When none is free, the VMNodePool's `Ready` condition says so.
- **Changes** are for new VMs. More or fewer `addresses` replace no VMs. Another `prefix`, `gateway` or
  `nameservers` makes the existing VMs [outdated](vmnodepool.md#replacing-them).
- **In the VM**, cloud-init sets the address up at the first boot, and calls the interface `eth0`. It needs an image
  that leaves its network to cloud-init, as cloud images do. Tested with Ubuntu 24.04, Debian 13, Rocky Linux 9 and
  10, Fedora 45 and openSUSE Leap 16.1.
- A VMTemplate with [`prepare`](vmtemplate.md) still needs DHCP while it is built.

### `extraNetworks`

More network interfaces for each VM, up to seven, for example for a storage network:

```yaml
spec:
  network:
    bridge: vmbr0
  extraNetworks:
    - bridge: vmbr1
      vlan: 30
      mtu: 9000
      ipv4:
        addresses: ["198.51.100.100-198.51.100.150"]
        prefix: 24
```

`bridge`, `vlan`, `model` and `mtu` are as in `network`. The addresses are always static, and chosen as
[described above](#static-addresses); the VMNodePool's `status.vms` has them in `extraAddresses`.

- **The first interface stays the main one.** It has the default route and the nameservers, `status.addresses` shows
  its addresses, and HostConfigs log in there. When a HostConfig joins the VM to Kubernetes, the node gets the first
  interface's address. With DHCP there, make sure that a VM keeps its address, since a node's can't change.
- **An extra network has no gateway**, so VMs only reach machines in that network through it. If its router announces
  IPv6, VMs do take an IPv6 address and route from it.
- **In the VM** the interfaces are called `eth0`, `eth1` and so on, in this order. A firewall in the VM may need rules
  for them.
- **The token** needs `SDN.Use` on each bridge and VLAN, see [the installation](../getting-started/installation.md).
  Without it, Proxmox refuses to configure the VM, and its `message` says which one is missing.
- **Changes** are for new VMs, and make the existing ones [outdated](vmnodepool.md#replacing-them), except for changes
  of `addresses`.

### `firewall`

Rules that Proxmox applies to the traffic of each VM, on all its interfaces. They work outside the VM, so nothing in
it can change them. This example is for workers with flannel as the network plugin:

```yaml
spec:
  firewall:
    rules:
      - comment: SSH, for HostConfigs. Their Jobs run on any node
        protocol: tcp
        ports: ["22"]
        peers: ["192.0.2.0/24"]
      - comment: kubelet, for logs, kubectl exec and metrics
        protocol: tcp
        ports: ["10250"]
        peers: ["192.0.2.0/24"]
      - comment: flannel's VXLAN, between all nodes
        protocol: udp
        ports: ["8472"]
        peers: ["192.0.2.0/24"]
      - comment: Services of the type NodePort
        protocol: tcp
        ports: ["30000-32767"]
```

| Field | Default | Meaning |
|---|---|---|
| `defaultIn` | `Drop` | what happens to incoming traffic that no rule is about: `Accept`, `Drop`, or `Reject`, which tells the sender |
| `defaultOut` | `Accept` | the same for outgoing traffic |
| `rules[].direction` | `In` | `In` for traffic to the VM, or `Out` |
| `rules[].action` | `Accept` | `Accept`, `Drop` or `Reject` |
| `rules[].protocol` | all | `tcp`, `udp`, `sctp`, `icmp`, `ipv6-icmp`, `esp`, `ah` or `gre` |
| `rules[].ports` | all | up to 7 destination ports or ranges, such as `30000-32767` |
| `rules[].peers` | all | addresses or networks at the other end, all IPv4 or all IPv6 |
| `rules[].comment` | none | shown in Proxmox |

The first rule that fits decides. Replies to allowed traffic, and getting an address by DHCP or IPv6, always work.

- **Proxmox's firewall must be on for the whole cluster,** at *Datacenter → Firewall → Options*. Otherwise the rules do
  nothing. The operator doesn't turn it on, because that also blocks most traffic to the Proxmox nodes themselves: read
  [Proxmox's documentation](https://pve.proxmox.com/pve-docs/chapter-pve-firewall.html) first. If the token has
  `Sys.Audit` on `/`, the message of the `Ready` condition says when it's off. It doesn't need this right otherwise.
- **Wrong rules can take nodes offline.** Nodes need more than Kubernetes' own ports: your network plugin, storage and
  load balancer have theirs. Try rules with one VM first.
- **A VM never starts without its rules.** If they can't be set, it stays off, and its `message` says why.
- **Changes reach running VMs,** within minutes and without a restart. The operator also looks every 30 minutes, and puts
  back what was changed in Proxmox.
- **VMs from before** you added `firewall` don't get one while they run. They become
  [outdated](vmnodepool.md#replacing-them). VMs keep their rules when you remove it.
- **Rules made by hand** stay, but count after the operator's. Those are the ones with a comment that begins with `pvekit`.
- **It doesn't see traffic between pods** on network plugins with a tunnel, such as flannel's VXLAN. Use Kubernetes'
  NetworkPolicies for that.

The token needs no more rights than usual: `VM.Config.Network` on the operator's pool.

### `user` and `sshAuthorizedKeys`

`user` renames the image's default user (for example `ubuntu`); the user keeps the
image's defaults (sudo rights, shell, groups). Leave it out to keep the image's name.
`sshAuthorizedKeys` are added to that user. Set the user here or in `userData`, not in
both (`InvalidUserData` otherwise).

### `userData`

A cloud-config document. It must start with `#cloud-config`, which the API server
checks, and be a valid YAML mapping, which the controller checks (`InvalidUserData`). The keys
that the operator adds to must be lists, or empty.
The operator merges its own settings into it for each VM, keeping your document's
formatting and comments:

| Key | Set by the operator |
|---|---|
| `hostname` | the VM's name (`preserve_hostname: false`) |
| `user` | `{name: <user>}` when `user` is set |
| `ssh_authorized_keys` | `sshAuthorizedKeys`, **appended** to yours |
| `packages` | `qemu-guest-agent`, appended, with `installGuestAgent` |
| `runcmd` | `systemctl start qemu-guest-agent` **first**, with `installGuestAgent` |
| `runcmd` | the Kubernetes join steps, appended after your own commands (planned) |
| `write_files` | a script that tells the VM's public SSH host key where the guest agent may not read it, appended; see [HostConfig](hostconfig.md#ssh-required) |
| `write_files` | the kubeadm join configuration, appended (planned) |

Everything else is yours. Each VM also gets NoCloud `meta-data` with its name as
`instance-id` and `local-hostname`. Don't put secrets in `userData`: anyone who can read
the CloudInitConfig, or the ISO in Proxmox, can read it.

For example, this CloudInitConfig:

```yaml
spec:
  user: ops
  sshAuthorizedKeys: [ssh-ed25519 AAAA... ops@example.com]
  userData: |
    #cloud-config
    # web servers
    packages: [nginx]
```

gives the VM `web-7xk2p` this `user-data`:

```yaml
#cloud-config
# web servers
packages: [nginx, qemu-guest-agent]
hostname: web-7xk2p
preserve_hostname: false
user:
  name: ops
ssh_authorized_keys:
  - ssh-ed25519 AAAA... ops@example.com
runcmd:
  - systemctl start qemu-guest-agent
write_files:
  - path: /var/lib/cloud/scripts/per-boot/pvekit-host-key
    # ...
```

### `installGuestAgent`

Default `true`. Cloud-init installs the QEMU guest agent (package `qemu-guest-agent`)
on first boot and starts it before your own `runcmd` commands. The operator reads each
VM's addresses from the agent, and a VM is only
[Ready](vmnodepool.md#vm-phases) once the agent reports one, which also shows that the
VM booted and ran cloud-init.

Set it to `false` when the template's image already runs the agent: the VM skips the
package install and comes up faster. The image must then start the agent itself. A VMTemplate can
[install it](vmtemplate.md#install-packages-first).

### `kubernetes`

When set, every VM joins the cluster the operator runs in. See
[Joining Kubernetes](#joining-kubernetes).

| Field | Default | Meaning |
|---|---|---|
| `apiServerEndpoint` | from `kube-public/cluster-info` | `host:port` of the API server VMs join |
| `tokenTTL` | `1h` | lifetime of each VM's bootstrap token |

### `tags`

Proxmox tags added to every VM, next to the operator's own. Lower-case letters,
digits and `_ . + -`. For tags of a single node pool, use its [`vm.tags`](vmnodepool.md#vm-required).

## Joining Kubernetes

> **Status:** planned. Today the field is validated and stored. To join VMs to the
> cluster now, use a [HostConfig](hostconfig.md#joining-the-cluster).

With `kubernetes` set, the operator turns each VM into a node with `kubeadm join`:

1. It creates a bootstrap token for the VM (a `bootstrap-token-*` Secret in
   `kube-system`, valid for `tokenTTL`).
2. It reads the cluster CA from the `kube-root-ca.crt` ConfigMap to pin it
   (`--discovery-token-ca-cert-hash`), and the API server address from `cluster-info`
   unless `apiServerEndpoint` is set.
3. It writes a kubeadm `JoinConfiguration` with the node name, labels and taints from
   the VMNodePool, and appends `kubeadm join --config ...` to `runcmd`.
4. Once the node registers, it deletes the token and marks the VM `Ready` when the node
   is.

The image or `userData` must provide a container runtime, `kubeadm` and `kubelet`
matching the cluster's version. A template with them pre-installed (a "golden image")
joins in about a minute; installing them from `userData` takes a few more.

## Status

```yaml
status:
  observedGeneration: 1
  templates:
    - node: pve1
      vmid: 9000
  conditions:
    - type: Ready
      status: "True"
      reason: Ready
      message: template named "ubuntu-24.04" found on 1 node(s); storages are usable
```

### Conditions

| Type | Status | Reason | Meaning |
|---|---|---|---|
| `Ready` | True | `Ready` | template and storages exist and are usable |
| `Ready` | False | `TemplateNotFound` | no template matches, or the token has no grant on it |
| `Ready` | False | `TemplateNotUsable` | the template has the tag `pvekit`, which marks the operator's own VMs. Its clones would start without their settings, so remove the tag from the template. Or `cloneMode` is `Linked`, and the storage can't do it or isn't the template's |
| `Ready` | False | `StorageNotFound` | a storage doesn't exist, is disabled or the token has no grant on it |
| `Ready` | False | `StorageContentMissing` | `storage` doesn't allow `images`, or `isoStorage` doesn't allow `iso` |
| `Ready` | False | `InvalidUserData` | `userData` isn't a valid YAML mapping, has something else than a list where the operator adds to it, such as `runcmd: reboot`, or sets the user that `user` also sets |
| `Ready` | False | `Paused` | it is [paused](../operations.md#pausing); the rest of the message says how it is otherwise |
| `Ready` | Unknown | `ProxmoxError` | the API couldn't be reached; retried with backoff |

The controller checks each config again every `resyncPeriod`, so fixing something on
the Proxmox side (adding a grant, creating the template) clears the condition without
touching the resource.

## Validation

The API server rejects a CloudInitConfig when:

- `template` sets both or neither of `name` and `vmid`;
- `template.vmid` is below 100;
- `userData` doesn't start with `#cloud-config`;
- `network.vlan` is outside 1–4094, or `network.model` isn't a known model;
- a tag or `user` has characters Proxmox or Linux doesn't accept;
- `kubernetes.apiServerEndpoint` isn't `host:port`.

## Changing a CloudInitConfig

Changes apply to VMs created afterwards: the operator configures a VM only before its
first start. Existing VMs keep what they were built with; scale the VMNodePool down and
up to replace them.
