# VMNodePool

A VMNodePool is a pool of identical Proxmox VMs built from a
[CloudInitConfig](cloudinitconfig.md). It sets how many VMs the pool keeps, how big
they are, where they run and, for VMs that join Kubernetes, the labels and taints of
their nodes and how far the pool may grow for pending pods. It is the operator's
counterpart to Karpenter's NodePool.

- **Scope:** cluster
- **Short name:** `vmnp` (`kubectl get vmnp`)
- **Scale subresource:** yes (`kubectl scale vmnodepool <name> --replicas N`)
- **Field reference:** [API reference → VMNodePool](../reference/api.md#vmnodepool)

> **Status:** today the controller checks the node pool (its CloudInitConfig, VM size and
> placement) and reports conditions; creating VMs and scaling for pending pods are
> planned. See the [project status](../README.md#project-status).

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
    memory: 4Gi
    diskSize: 32Gi
```

A pool of Kubernetes workers that keeps one node and grows for pending pods up to five
(its CloudInitConfig sets `kubernetes`):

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
  vm:
    cores: 4
    memory: 8Gi
    diskSize: 64Gi
    cpuType: host
  placement:
    nodes: [pve1, pve2, pve3]
  kubernetes:
    labels:
      workload: batch
    taints:
      - key: workload
        value: batch
        effect: NoSchedule
  disruption:
    consolidateAfter: 10m
```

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

### `limits`

Ceilings for the whole pool; any unset field has no limit. The operator never creates
a VM that would take the pool over one of them, and reports pods it couldn't make room
for. `replicas` must not exceed `maxVMs`.

| Field | Meaning |
|---|---|
| `maxVMs` | most VMs |
| `cores` | most CPU cores in total |
| `memory` | most memory in total |

### `vm` (required)

| Field | Default | Meaning |
|---|---|---|
| `cores` | `2` | CPU cores, 1–512 |
| `memory` | required | memory, a whole number of MiB (`4Gi`, `3072Mi`), at least `16Mi` |
| `diskSize` | template's size | grow the boot disk to this size (whole MiB); disks are never shrunk |
| `cpuType` | template's type | Proxmox CPU type, for example `host` or `x86-64-v2-AES` |
| `startOnBoot` | `true` | start the VM when its Proxmox node boots |

Several sizes means several VMNodePools: unlike Karpenter's instance types, a pool has a
single VM size.

### `placement`

`nodes` lists the Proxmox nodes VMs may run on; empty means any node the operator can
see. Each node in the list must exist (`NodeNotFound` otherwise). New VMs go to the node
with the fewest VMs of this pool, and among those to the one with the most free memory.

### `kubernetes`

Labels and taints of the nodes the VMs register as, applied when they join. Ignored
when the CloudInitConfig doesn't join Kubernetes. The operator also adds (planned):

| Label | Value |
|---|---|
| `pvekit.dev/vmnodepool` | the VMNodePool's name |
| `pvekit.dev/proxmox-node` | the Proxmox node the VM runs on |

### `disruption`

`consolidateAfter` (default `5m`) is how long a node the operator added must run
nothing but DaemonSet pods before it is drained and its VM deleted. `Never` turns
scale-down off. Durations combine `h`, `m` and `s`: `1h30m`, `90s`.

## Scaling for pending pods

> **Status:** planned.

For VMNodePools whose CloudInitConfig joins Kubernetes, the operator watches for pods the
scheduler can't place (`PodScheduled=False`, reason `Unschedulable`). For each such pod
it checks whether a new VM of a pool would take it:

- the pod tolerates the pool's taints;
- the pod's node selector and required node affinity match the pool's labels;
- the pod's requests fit in one VM, after the kubelet's reserved resources.

It packs the pending pods that fit onto as few new VMs as possible, counting VMs that
are still starting, and creates them within `limits`. When several pools fit, it picks
the one with the smallest VMs that hold the largest pod.

Nodes the operator added are removed once they have run only DaemonSet pods for
`consolidateAfter`, never taking the pool below `replicas`. Removal cordons and drains
the node (respecting PodDisruptionBudgets), deletes the Node and then the VM.

## VM phases

Each VM in `status.vms` has a phase:

| Phase | Meaning |
|---|---|
| `Creating` | being cloned and configured |
| `Starting` | started, booting |
| `Joining` | running, joining Kubernetes (only when the config joins Kubernetes) |
| `Ready` | running, and its node is Ready when it joins Kubernetes |
| `Deleting` | being drained and deleted |
| `Failed` | couldn't be created or started; `message` says why |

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
      createdAt: "2026-10-09T15:04:05Z"
    - name: web-q9d4m
      vmid: 8002
      node: pve2
      phase: Ready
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
| `Ready` | True | `Ready` | every VM is Ready and the pool has at least `replicas` VMs |
| `Ready` | False | `CloudInitConfigNotFound`, `CloudInitConfigNotReady` | as above |
| `Ready` | False | `InvalidSpec` | `vm.memory` or `vm.diskSize` isn't a whole number of MiB, or memory is below 16Mi |
| `Ready` | False | `NodeNotFound` | a node in `placement.nodes` doesn't exist or the token can't see it |
| `Ready` | False | `Provisioning` | the spec is valid and VMs are being created |
| `Ready` | Unknown | `ProxmoxError` | the API couldn't be reached; retried with backoff |

## Validation

The API server rejects a VMNodePool when:

- `cloudInitConfigRef.name` is empty;
- `replicas` is negative or above `limits.maxVMs`;
- `vm.cores` is outside 1–512;
- `disruption.consolidateAfter` isn't a duration like `5m` or `Never`.

## Deleting a VMNodePool

> **Status:** planned.

Deleting a VMNodePool deletes its VMs first: nodes are drained, Nodes deleted, VMs shut
down and destroyed with their disks. The node pool disappears once its last VM is gone.
