# Troubleshooting

With the [Grafana dashboard](operations.md#prometheus-and-grafana), start there: *Needs
attention* lists what isn't Ready and why. Otherwise:

Start with the resource's own explanation. Every resource has a `Ready` condition with a
reason and a message:

```bash
kubectl describe vmnodepool <name>      # or cloudinitconfig, hostconfig
```

If that isn't enough, read the operator's log:

```bash
kubectl -n proxmox-operator logs deploy/proxmox-operator
```

It names the VM, the Proxmox node and the step. `--set logLevel=debug` on `helm upgrade` adds
each step and each Proxmox request that changes something. [Logs](operations.md#logs) has the
levels, the fields and queries for one VM.

## The operator doesn't start

| Log message | Fix |
|---|---|
| `invalid Proxmox configuration` | the URL, token ID or CA file is malformed; the message says which |
| `invalid --vmid-range` | `proxmox.vmidRange` must be `MIN-MAX` |
| `unable to set up the controller` with `no matches for kind` | a CRD is missing: [apply the CRDs](getting-started/installation.md#upgrading) |

If the pod is `Pending`, no node accepts it. The operator never runs on its own workers: see
[Where the operator runs](getting-started/installation.md#where-the-operator-runs).
If there is no pod at all, look at the ReplicaSet's events:
`kubectl -n proxmox-operator describe replicaset`.

## Proxmox can't be reached

The log says `cannot reach the Proxmox VE API`, and resources have the reason
`ProxmoxError`.

| Error | Cause |
|---|---|
| `302` or another `3xx` | the URL leads to something that redirects, for example a proxy's login page. Use the address of the API itself; the operator doesn't follow redirects, to protect the token |
| `401` | wrong token ID or secret; the ID has the form `user@realm!token` |
| `403` | the token misses a grant; see [Permissions of the Proxmox token](security.md#permissions-of-the-proxmox-token) |
| `x509: certificate signed by unknown authority` | set [`proxmox.caConfigMap`](getting-started/installation.md#self-signed-certificates) |
| `connection refused`, `i/o timeout` | wrong URL or port, or a firewall between the pods and Proxmox |

## CloudInitConfig isn't Ready

| Reason | Fix |
|---|---|
| `TemplateNotFound` | check the name, that it's a *template*, and that the token has [a grant on it](getting-started/installation.md#adding-templates-storages-or-vlans-later). A template without a grant looks the same as a missing one |
| `TemplateNotUsable` | the template has the tag `pvekit`, for example because it was made from a VM of the operator. Remove the tag from the template, under *Tags* at the top of its page. With `cloneMode: Linked`, the message may name [a storage that doesn't fit](concepts/cloudinitconfig.md#clonemode) |
| `StorageNotFound` | the same, for `storage` or `isoStorage` |
| `StorageContentMissing` | allow *Disk image* on `storage` and *ISO image* on `isoStorage`, under *Datacenter → Storage* |
| `InvalidUserData` | `userData` isn't valid YAML, or sets the user that `user` also sets |

Changes in Proxmox are noticed within five minutes (`resyncPeriod`).

## VMs aren't created

Read the VMNodePool's `Ready` condition and events.

| What you see | Cause |
|---|---|
| `CloudInitConfigNotReady` | fix the CloudInitConfig first |
| `LimitReached` | `limits`, no online node, or a wait after a failed clone; the message says which |
| `NodeNotFound` | a name in `placement.nodes` is wrong |
| a VM is `Creating` with `waiting for ... to see the disk` | another Proxmox node wrote the disks, and the shared storage doesn't show them yet. It goes on by itself, after two minutes at the latest |
| `CreateFailed` event | the clone failed. The message is Proxmox's: often a full storage, or a missing `SDN.Use` on the VLAN |
| `CreateFailed` event with `couldn't be set up on ... and makes way for another` | the clone worked, but not what follows, such as growing the disk or the first start. The end of the message says why, for example a full storage or a CPU type that the node doesn't have. The operator tries again with a new VM |
| `CreateFailed` event with `disk image ... already exists` | an old VM left a disk behind. The operator goes on with another VMID. To free the old one, check that no VM or backup uses the disk, and delete it from the storage |

## Pods stay Pending and no VM is added

This is about pools that [follow the load](guides/scale-with-the-load.md). Ask the pod first, then the pool:

```bash
kubectl describe pod <pod>      # the event NoVMAdded says why
kubectl get vmnodepool <name> -o jsonpath='{.status.conditions[?(@.type=="ScalingForPendingPods")]}'
```

| What you see | Cause |
|---|---|
| no condition `ScalingForPendingPods` | the pool has no `scaling.pendingPods: true` |
| `NotAllowed` | the Helm value `scaleForPendingPods` is off |
| `NotJoined` | no HostConfig with `kubeadmJoin`, `k3sJoin` or `rke2Join` points at the pool, or it is paused |
| `LimitReached` | the pool's `limits` allow no more VMs |
| `its node selector or node affinity doesn't match` | the label isn't one of the pool's: add it to `kubernetes.labels` |
| `it doesn't tolerate the pool's taint` | add the toleration to the pod |
| `it requests ..., and a VM of this pool has ...` | the pod is larger than a VM of the pool |
| `there is room for it on node ...` | something else keeps the pod off that node, and another VM wouldn't help. The scheduler's own event says what |
| `the pods it must run next to are on other nodes` | its pod affinity ties it to those nodes. Make room there, or use the preferred form of the rule |
| `no VM has room for it together with the pods it must run next to` | they don't fit on one VM of any pool: use larger VMs, or fewer replicas |
| `isn't supported`, `aren't supported` | the pod has a [rule the operator doesn't judge](concepts/vmnodepool.md#scaling-for-pending-pods) |

## The first pod on a new node has warnings

`FailedCreatePodSandBox` on a pod that was waiting for the node is harmless when it goes away within a minute. Kubernetes tries
again by itself.

| The message has | Cause |
|---|---|
| `failed to setup network`, such as `open /run/flannel/subnet.env: no such file or directory` | the node was `Ready` a moment before its network add-on ran. With flannel this is normal, and costs the first pod about 15 seconds |
| `failed to pull image` and `429 Too Many Requests` | the registry limits how much your network downloads, for example after many new VMs in a short time |

If the first one stays, look at the network add-on's pod on that node: `kubectl get pods -A -o wide --field-selector spec.nodeName=<node>`.

## VMs stay in Starting

The VM runs, but its QEMU guest agent doesn't answer. After 30 minutes it's `Failed`, but
the operator keeps checking. On slow storage the first boot alone can take ten minutes: raise
the Helm value `vmReadyTimeout` if your VMs need longer. Otherwise open the VM's console in
Proxmox and check, in this order:

1. **Did it boot?** If not, the template is broken.
2. **Does it have an address?** `ip addr`. If not, there is no DHCP on that bridge or VLAN, or
   the DHCP server has no free address left. VMs that were powered off, not shut down, keep
   theirs until the lease expires.
3. **Did cloud-init finish?** `cloud-init status --long`, and
   `/var/log/cloud-init-output.log`.
4. **Is the agent running?** `systemctl status qemu-guest-agent`. Installing it needs
   internet access.
5. **May the token ask it?** The VM's message in the VMNodePool's status says if a
   privilege is missing.

## A program stops with `Illegal instruction`

Its VM probably has Proxmox's basic CPU model. The message can also name a missing feature, such as SSE4.2 or AVX. Check it on the
node: `grep -m1 "model name" /proc/cpuinfo` then says `Common KVM processor`. Set a
[CPU type](concepts/vmnodepool.md#cpu-type) in the VMNodePool, and replace its VMs.

## VMs get the same address

The template has a machine ID that every clone shares, and many systems identify themselves to DHCP with it. Cloud
images are fine as long as the template was never started. For a template made from a VM that ran, empty the ID
before you convert it:

```bash
sudo cloud-init clean --machine-id --logs
sudo poweroff
```

## HostConfig fails

See [When something goes wrong](guides/join-hosts.md#when-something-goes-wrong) in the
guide. The Job's log has Ansible's output:

```bash
kubectl -n proxmox-operator get jobs -l pvekit.dev/hostconfig=<name>
kubectl -n proxmox-operator logs job/hostconfig-<name>-<number>
```

Jobs are deleted after a day.

## A resource won't delete

A VMNodePool waits until its VMs are gone from Proxmox. Look at its condition and events: a
VM that was moved out of the pool has a `VMOutsidePool` event and must be deleted by hand.
Compare its name in Proxmox with the one in the event first: somebody else's VM can have the
VMID by now. A [paused](operations.md#pausing) node pool waits until you resume it.

Only if Proxmox is gone for good, remove the finalizer. **The VMs are then left behind**:

```bash
kubectl patch vmnodepool <name> --type=merge -p '{"metadata":{"finalizers":null}}'
```

## Asking for help

Open an [issue](https://github.com/Ken501/proxmox-operator/issues) with:

- the operator's version, Kubernetes' (`kubectl version`) and Proxmox's (`pveversion`);
- the resource: `kubectl get <kind> <name> -o yaml`;
- the operator's log from around the problem.

Remove addresses, keys and tokens first. Report security problems
[privately](../SECURITY.md).
