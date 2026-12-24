# Prepare Proxmox

The operator talks to the Proxmox VE API with an API token. This page sets up a
dedicated user whose token can do exactly what the operator needs and nothing more:

- create and delete VMs, but only inside one **resource pool**;
- clone your **templates**, but not change or delete them;
- write disks to **one storage**, and cloud-init ISOs to **another**;
- attach VMs to **one bridge or VLAN**;
- read the nodes' status, to place VMs;
- ask its VMs' **QEMU guest agent** for their IP addresses.

It takes about five minutes. Run the commands as `root` on any node of the cluster
(the configuration is cluster-wide), or use the web UI equivalents under
*Datacenter → Permissions*.

Requirements: Proxmox VE 8 or later (the operator is developed against 8.4).

## 1. Fill in your values

```bash
POOL=proxmox-operator          # resource pool for the operator's VMs
USER=proxmox-operator@pve      # the operator's user (pve realm: no Linux account)
TEMPLATES="9000"               # VMIDs of the templates VMs are cloned from
DISK_STORAGE=local-lvm         # storage for the VMs' disks (content: images)
ISO_STORAGE=operator-cloudinit # storage for cloud-init ISOs (created below)
BRIDGE=vmbr0                   # bridge the VMs attach to
VLAN=                          # VLAN tag the VMs use, or empty for untagged
AGENT_PRIV=VM.Monitor          # Proxmox VE 8; on Proxmox VE 9: VM.GuestAgent.Audit
```

`AGENT_PRIV` lets the operator read its VMs' addresses from the QEMU guest agent.
Proxmox VE 9 has a dedicated, read-only privilege for it; version 8 only has
`VM.Monitor` (see [What each grant is for](#what-each-grant-is-for)). Check your version
with `pveversion`.

If several templates share a name, for example one per node, list all their VMIDs in
`TEMPLATES`.

## 2. Create the pool, the roles and the ISO storage

```bash
pveum pool add "$POOL" --comment "VMs managed by proxmox-operator"

pveum role add ProxmoxOperatorVM --privs "VM.Allocate VM.Audit VM.Config.CDROM VM.Config.CPU VM.Config.Cloudinit VM.Config.Disk VM.Config.HWType VM.Config.Memory VM.Config.Network VM.Config.Options VM.PowerMgmt Pool.Audit $AGENT_PRIV"
pveum role add ProxmoxOperatorTemplate --privs "VM.Audit VM.Clone"
pveum role add ProxmoxOperatorDisk --privs "Datastore.AllocateSpace Datastore.Audit"
pveum role add ProxmoxOperatorISO --privs "Datastore.Allocate Datastore.AllocateTemplate Datastore.Audit"
pveum role add ProxmoxOperatorNetwork --privs "SDN.Use"
pveum role add ProxmoxOperatorNodeAudit --privs "Sys.Audit"

pvesm add dir "$ISO_STORAGE" --path /var/lib/proxmox-operator/cloudinit --content iso
```

The ISO storage is a plain directory on each node. The operator uploads each VM's
cloud-init ISO to the node the VM runs on and deletes it with the VM; each ISO is a few
kilobytes. It is **dedicated** because deleting an ISO needs
`Datastore.Allocate`, which allows deleting *any* volume on that storage: on a storage
of its own, that right can't touch anything else.

## 3. Create the user, grant the roles and create the token

```bash
pveum user add "$USER" --comment "proxmox-operator"

pveum acl modify "/pool/$POOL" --users "$USER" --roles ProxmoxOperatorVM
for id in $TEMPLATES; do
  pveum acl modify "/vms/$id" --users "$USER" --roles ProxmoxOperatorTemplate
done
pveum acl modify "/storage/$DISK_STORAGE" --users "$USER" --roles ProxmoxOperatorDisk
pveum acl modify "/storage/$ISO_STORAGE" --users "$USER" --roles ProxmoxOperatorISO
pveum acl modify "/sdn/zones/localnetwork/$BRIDGE${VLAN:+/$VLAN}" --users "$USER" --roles ProxmoxOperatorNetwork
pveum acl modify /nodes --users "$USER" --roles ProxmoxOperatorNodeAudit

pveum user token add "$USER" operator --privsep 0 --comment "proxmox-operator"
```

The last command prints the token's secret **once**. Keep it for
[the installation](installation.md):

| Value | Example |
|---|---|
| Token ID | `proxmox-operator@pve!operator` |
| Token secret | the `value` column `pveum` printed |

`--privsep 0` makes the token carry the user's permissions, so all grants go to the
user. The user has no password and can't log in to the web UI.

## What each grant is for

| Path | Role | Privileges | Why |
|---|---|---|---|
| `/pool/<pool>` | ProxmoxOperatorVM | `VM.Allocate` | create VMs in the pool, delete them |
| | | `VM.Audit` | read VM configuration and status |
| | | `VM.Config.*` | set CPU, memory, disks, network, CD-ROM, cloud-init and options (name, tags, start at boot) on its VMs |
| | | `VM.PowerMgmt` | start and shut down its VMs |
| | | `Pool.Audit` | list the pool's members |
| | | `VM.Monitor` (PVE 8) or `VM.GuestAgent.Audit` (PVE 9) | read each VM's addresses from its QEMU guest agent; see the note below |
| `/vms/<template>` | ProxmoxOperatorTemplate | `VM.Clone`, `VM.Audit` | clone the template and read its configuration |
| `/storage/<disk storage>` | ProxmoxOperatorDisk | `Datastore.AllocateSpace`, `Datastore.Audit` | write the clones' disks, check the storage |
| `/storage/<ISO storage>` | ProxmoxOperatorISO | `Datastore.AllocateTemplate` | upload cloud-init ISOs |
| | | `Datastore.Allocate` | delete them again |
| | | `Datastore.Audit` | check the storage |
| `/sdn/zones/localnetwork/<bridge>[/<vlan>]` | ProxmoxOperatorNetwork | `SDN.Use` | attach VMs to the bridge (and VLAN); see the note below |
| `/nodes` | ProxmoxOperatorNodeAudit | `Sys.Audit` | read nodes' free memory to place VMs (read-only) |

**Guest agent note.** On Proxmox VE 9, `VM.GuestAgent.Audit` allows only informational
agent commands. On Proxmox VE 8 the agent needs `VM.Monitor`, which also covers the
agent's `exec` and file commands and read-only (`info`) QEMU monitor commands; other
monitor commands need `Sys.Modify`, which the token doesn't have. Granted on the pool,
it reaches only the operator's own VMs, which the token can already rebuild with any
cloud-init, so it adds no new reach. Without it, VMs never become Ready (the message
says which privilege is missing).

**Network note.** Proxmox checks `SDN.Use` for the template's network when cloning,
before the operator sets the VM's own. If the template's `net0` uses another VLAN than
the VMs, grant the role on that VLAN too, or on the whole bridge
(`/sdn/zones/localnetwork/<bridge>`).

Because VM rights apply to the pool, the token can't see or touch any VM outside it,
and every VM it creates goes into it. The operator only ever deletes VMs it created,
but the pool makes that a guarantee rather than a promise.

## Verify

From any machine that reaches the API (replace the URL, ID and secret):

```bash
curl -s -H 'Authorization: PVEAPIToken=proxmox-operator@pve!operator=<secret>' \
  https://pve.example.com:8006/api2/json/cluster/resources?type=vm | jq '.data[] | {vmid, name, template}'
```

You should see your templates, and no other VM.

## Templates

VMs are full clones of a template. The template needs:

- **cloud-init** installed (all distribution cloud images have it);
- an **empty machine ID**, or several VMs may get the same address. Cloud images that were
  never started have one; see
  [Two VMs with the same address](plan-your-cluster.md#two-vms-with-the-same-address);
- one boot disk. The operator grows it to the VMNodePool's `diskSize`; the image's
  cloud-init grows the partition and file system on first boot.

The Proxmox cloud-init drive of the template is replaced by the operator's own ISO in
each clone. The operator enables the **QEMU guest agent** on each VM, and cloud-init
installs it (`qemu-guest-agent`) on first boot, so stock cloud images work. If your
image already runs the agent, set `installGuestAgent: false` on the CloudInitConfig to
skip the install and boot faster.

## Adding templates, storages or VLANs later

Each new template, disk storage or VLAN the operator should use needs its own grant,
for example:

```bash
pveum acl modify /vms/9001 --users proxmox-operator@pve --roles ProxmoxOperatorTemplate
```

Until then, CloudInitConfigs that use it report `TemplateNotFound` or
`StorageNotFound`, since the token can't see it.

## Related

- [Install the operator](installation.md)
- [Proxmox VE user management](https://pve.proxmox.com/pve-docs/chapter-pveum.html)
