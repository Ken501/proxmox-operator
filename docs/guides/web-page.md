# See the cluster on a web page

The operator comes with a web page that shows your Proxmox cluster as a map: its nodes, the VMs, containers and
templates on them, and the storages, each with its state and what is wrong. The VMs in the operator's pool are
marked.

Above the map is what the operator does: each VMNodePool with its VMs, and each HostConfig with its hosts. Select a
VMNodePool or HostConfig to see its conditions and recent events. Select a VM to see its phase, its Kubernetes node,
the last run of each HostConfig on it, and the reason when something is wrong.

Select a Proxmox node, a VM or a container to see its CPU, memory, network and disk use over the last hour, day, week
or month. These are the averages that Proxmox keeps itself. Move over a chart, or use the slider below, to read the
values of one moment. A gap is a time in which Proxmox measured nothing, for example because the VM was off. For
Proxmox nodes there is no disk use.

Select a storage to see what is in it: ISO images, container templates and images to import, each with its size and
date. Proxmox doesn't list disks and backups to a token that may only read. The rights for that also allow changing
them, so don't give them to this token.

When Ceph runs on your Proxmox nodes, its health, disks (OSDs) and pools are there too. Select "Health" to see
everything that Ceph complains about, its monitors and its placement groups. The page asks for this twice a minute at
most. It leaves Ceph out when there is none, or when the token may not read it: that needs `Sys.Audit` or
`Datastore.Audit` on `/`.

Each node also shows its disks. A disk is "worn" when an SSD has used 90% or more of the life its maker rated it for,
and "failing" when its own check (SMART) says so. A worn SSD can still work for long, but plan to replace it. Select
the node to see its network interfaces; one that should be up but is down is shown with the node's problems. The page
asks for these every 10 minutes at most. This needs `Sys.Audit` on the node.

When Proxmox HA manages VMs or containers, or replication jobs copy their disks to another node, these are there with
their state and what is wrong. This needs `Sys.Audit` on `/`.

"Virtual networks" shows the zones, networks and subnets of Proxmox's software-defined networks, when there are any. It
names changes that someone made but didn't apply yet, and networks that don't work on a node. This needs `SDN.Audit`
on `/sdn`.

"Firewall" shows whether the cluster's firewall is on, its rules, and the security groups and IP sets that rules can use.
The details of a node, VM or container show its own firewall. They warn when a VM's firewall is turned on without
effect, because the cluster's is off or its network cards leave it out, and mark rules that Proxmox skips because of
a mistake in them. This needs `Sys.Audit` on `/`, on the node for its firewall, and `VM.Audit` for a VM's.

"Backups" shows each backup job of Proxmox with its last and next run. Select one whose last run failed to see which
guest and why. Below are the guests that no job covers; the operator's own VMs aren't among them, because it replaces
them instead. This needs `Sys.Audit` on `/`.

At the bottom are the latest tasks of the cluster: what runs now, and how the past ones ended. Select one to read its
log. A past task that failed doesn't count in the number of problems, but "Only problems" shows it. This needs
`Sys.Audit` on `/`; without it, Proxmox lists no tasks.

The page only shows things, unless you let chosen groups [take actions](#let-people-take-actions). It is off by
default, and runs in a pod of its own, so a problem with it can't affect the operator or your VMs.

There are two ways to open it:

- **With `kubectl port-forward`,** as set up below. The page then only listens inside its pod, and whoever may use
  port-forward in the operator's namespace can see it.
- **At an address of its own,** where people [sign in](sign-in.md): with GitHub, Google, LDAP or others, or with
  accounts that you create. Only members of the groups you choose get in.

## 1. Create a token that may only read

Don't use the operator's token: it may change VMs. How much the page shows depends on what you give the new token.
Run one of these as `root` on a Proxmox node.

**The whole cluster**, with Proxmox's own role for reading:

```bash
pveum user add proxmox-ui@pve
pveum acl modify / --users proxmox-ui@pve --roles PVEAuditor
pveum user token add proxmox-ui@pve page --privsep 0
```

**Only the operator's VMs**, here in the pool `proxmox-operator`:

```bash
pveum role add ProxmoxOperatorUI --privs "VM.Audit Pool.Audit"
pveum user add proxmox-ui@pve
pveum acl modify /pool/proxmox-operator --users proxmox-ui@pve --roles ProxmoxOperatorUI
pveum user token add proxmox-ui@pve page --privsep 0
```

The page then shows the nodes these VMs run on as "unknown", because the token may not read them. It says which
permission is missing.

The last command prints the token's secret **once**. Put it in a Secret:

```bash
kubectl -n proxmox-operator create secret generic proxmox-ui \
  --from-literal=tokenID='proxmox-ui@pve!page' \
  --from-literal=tokenSecret='<the token secret>'
```

## 2. Turn the page on

In your Helm values:

```yaml
ui:
  enabled: true
  existingSecret: proxmox-ui
```

The address of Proxmox, and whether its certificate is checked, are the operator's `proxmox.*` values.

The page's pod gets a ServiceAccount of its own, which may list VMNodePools, HostConfigs, nodes, and the events in the
namespace `default`, where Kubernetes keeps those of the operator's resources. It can't read Secrets or pods, and
without [actions](#let-people-take-actions) it can't change anything either. To do without it, and without the operator's part of the page, set `ui.operatorResources: false`.

## 3. Open it

```bash
kubectl -n proxmox-operator port-forward deploy/proxmox-operator-ui 8082
```

Then open <http://localhost:8082>. The Deployment's name begins with the name of your Helm release when that isn't
`proxmox-operator`. The local port may be another one, such as `9000:8082`, but the address has to be
`localhost`: the page refuses other names, so that no website can read it through your browser.

## Let people take actions

People in groups that you choose can change some things from the page. Select a VM of a VMNodePool, or a HostConfig:

| Action | What it does |
|---|---|
| **Replace** a VM | the operator creates a new VM, moves the pods off the old one and deletes it, as described in [replacing one VM](../concepts/vmnodepool.md#replacing-one-vm). Until the VM is being deleted, **Don't replace it** takes that back |
| **Run again** a HostConfig | its playbooks run again on all its hosts, a few at a time as `rollout` says |

With [a second token](#start-and-stop-vms), they can also start, restart, shut down and stop VMs and containers.

It needs the page at [an address of its own](sign-in.md), since the page has to know who asks:

```yaml
ui:
  signIn:
    allowedGroups:
      - my-org:everyone    # may look
  actions:
    groups:
      - my-org:operators   # may look and take these actions
```

- **The page asks before it does anything.** What protects nodes and pods applies as usual, such as
  PodDisruptionBudgets and `pvekit.dev/do-not-disrupt`.
- **Who did what is recorded** in the log of the page's pod. For VMNodePools and HostConfigs there is an event too, for
  an hour, which the page and `kubectl describe` show. Everyone who may see the page sees these names.
- **Someone who leaves the group** can go on until their session ends, after 8 hours at most.
- **In Kubernetes, the page only sets the annotations** `pvekit.dev/replace` and `pvekit.dev/rerun`. The chart creates a
  ValidatingAdmissionPolicy that lets its pod change nothing else.

### Start and stop VMs

This works for every VM and container that you allow, also those that the operator didn't create. It takes another
Proxmox token, so that the page's first one can still only read. On a Proxmox node, as `root`:

```bash
pveum role add ProxmoxOperatorUIPower --privs "VM.PowerMgmt"
pveum user add proxmox-ui-power@pve
pveum acl modify /vms --users proxmox-ui-power@pve --roles ProxmoxOperatorUIPower
pveum user token add proxmox-ui-power@pve page --privsep 0
```

Instead of `/vms`, which is all of them, you can name a pool such as `/pool/test`, or single ones such as `/vms/105`.
Repeat the third line for more. Leave out what nobody should turn off from a web page, such as control plane nodes.

Put the token in a Secret of its own, and name it in the values:

```bash
kubectl -n proxmox-operator create secret generic proxmox-ui-power \
  --from-literal=tokenID='proxmox-ui-power@pve!page' \
  --from-literal=tokenSecret='<the token secret>'
```

```yaml
ui:
  actions:
    groups:
      - my-org:operators
    existingSecret: proxmox-ui-power
```

- **Restart** and **shut down** ask the guest. When it doesn't answer, Proxmox's task fails after a while, and the guest
  goes on running. **Stop** is like pulling the plug. It also ends a shutdown that still waits, except for guests that
  Proxmox HA manages. While a restart waits, the page says that you have to try again later.
- **The operator starts its own VMs again** when someone turns them off. To get rid of one, replace it or lower
  `replicas`.
- **The buttons are there for every guest** that runs or is stopped. Where the token may not do it, the page says so.
- **In Proxmox's task list,** all of this is by the user `proxmox-ui-power@pve`. Who it was is in the log of the page's pod.

## What the states mean

| State | Means |
|---|---|
| running, online, available | all is well |
| in progress, creating, joining… | Proxmox or the operator works on it |
| warning | it runs, but needs a look: for example its Kubernetes node isn't Ready, five minutes or more after it joined, or a HostConfig failed on it |
| ready, configured | the VM, VMNodePool or HostConfig is as it should be |
| filling up, almost full | a storage or a disk of Ceph has 85%, or 95%, in use |
| failed, offline | the cluster doesn't reach the node, or Proxmox HA gave up on the VM |
| stopped | it is off |
| healthy, worn, failing | what a disk tells about itself |
| up, down, out | Ceph reaches the disk, doesn't reach it, or reaches it but keeps no data on it |
| unknown, not available | Proxmox doesn't know, or the token may not read it; select the item to see why |

The page asks for news every 5 seconds while its tab is visible. Proxmox gets at most one round of questions in that
time, however many people look.

The same goes for Kubernetes. When one of them can't be reached, the page says so and still shows the other.

It never shows descriptions, cloud-init data or passwords, nor what is in the `spec` of a VMNodePool or HostConfig. For
the output of an Ansible run, see [HostConfig fails](../troubleshooting.md#hostconfig-fails).
