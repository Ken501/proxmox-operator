# Operations

Running proxmox-operator day to day: what to watch, back up and upgrade.

## Health

| Endpoint | Port | Meaning |
|---|---|---|
| `/healthz` | 8081 | the process is alive; Kubernetes restarts the pod otherwise |
| `/readyz` | 8081 | the process is ready |
| `/metrics` | 8080 | Prometheus metrics |

Neither probe checks Proxmox: an unreachable API shows in the resources' conditions as
`ProxmoxError`, and the operator retries.

At a glance:

```bash
kubectl get cloudinitconfigs,vmnodepools,hostconfigs
kubectl -n proxmox-operator logs deploy/proxmox-operator --since=10m
```

## Logs

The log is JSON, one object per line, on the pod's standard error.

| `logLevel` | Logs |
|---|---|
| `error` | only what failed and is retried |
| `info` | also what changed: each VM created, started, Ready, failed or deleted, each run of a HostConfig and its failed hosts, and each change of a `Ready` condition. Nothing is logged while nothing happens |
| `debug` | also each step of a VM, each Proxmox request that changes something or fails, and warnings of the Kubernetes API |
| `trace` | also every other Proxmox request. Many lines: use it for a short time |

Change it with `--set logLevel=debug` on `helm upgrade`. No level logs the parameters of a
request, tokens or keys.

These fields are the same on every line that has them:

| Field | Meaning |
|---|---|
| `controller`, `name` | `vmnodepool`, `cloudinitconfig` or `hostconfig`, and the resource's name |
| `reconcileID` | one pass over one resource; the lines of a pass share it |
| `vm`, `vmid`, `node` | the VM, and the Proxmox node it's on |
| `job`, `host` | a HostConfig's Job, and one of its hosts |
| `reason` | what happened; the same as in the resource's events and conditions |
| `step` | what the operator was doing with the VM |
| `method`, `path`, `status`, `duration` | a Proxmox request; `status` is 0 when there was no answer |
| `error` | what went wrong |

The life of one VM:

```bash
kubectl -n proxmox-operator logs deploy/proxmox-operator | jq -c 'select(.vm == "workers-x7k2p") | [.ts, .msg]'
```

In Grafana with Loki, where Alloy or another agent collects the pods' logs:

```logql
{namespace="proxmox-operator"} | json | vm="workers-x7k2p"
{namespace="proxmox-operator"} | json | level="error"
```

## Metrics

The operator serves the standard metrics of
[controller-runtime](https://book.kubebuilder.io/reference/metrics-reference), and none of
its own yet. The useful ones:

| Metric | Meaning |
|---|---|
| `controller_runtime_reconcile_total{controller,result}` | reconciliations by result |
| `controller_runtime_reconcile_errors_total{controller}` | failed reconciliations |
| `controller_runtime_reconcile_time_seconds` | how long they take |
| `workqueue_depth` | objects waiting |
| `rest_client_requests_total{code}` | calls to the Kubernetes API |

`controller` is `cloudinitconfig`, `vmnodepool` or `hostconfig`. With the Prometheus
Operator, set `metrics.serviceMonitor.enabled=true`. An alert to start from:

```yaml
- alert: ProxmoxOperatorErrors
  expr: sum by (controller) (rate(controller_runtime_reconcile_errors_total{controller=~"cloudinitconfig|vmnodepool|hostconfig"}[10m])) > 0
  for: 30m
  labels:
    severity: warning
  annotations:
    summary: proxmox-operator's {{ $labels.controller }} controller keeps failing
```

A resource can be not Ready without an error, for example with a wrong template name, so
also look at the conditions. `kubectl wait` works on them:

```bash
kubectl wait vmnodepool/workers --for=condition=Ready --timeout=30m
```

## High availability

`replicaCount: 2` runs a standby. One replica holds a Lease and acts; if it stops, another
takes over. While no replica runs, your VMs and nodes keep working: only changes and
repairs wait.

## Backup and restore

Keep your CloudInitConfigs, VMNodePools and HostConfigs in Git. Nothing else is needed to
rebuild them:

- **VMs** are found again in Proxmox by their description, and adopted. This only works in
  the *same* cluster, identified by the UID of its `kube-system` namespace. A rebuilt
  cluster has a new UID, so it leaves the old VMs alone and creates new ones.
- **HostConfigs** restored without their status run once more on every host. Hosts that
  joined are left alone, and your playbooks run again.
- **Secrets** (the Proxmox token, SSH keys) need your own backup.

The operator doesn't back up the VMs' disks.

## Upgrades

See [Upgrading](getting-started/installation.md#upgrading). Read the release notes first,
and apply the CRDs before the chart. An upgrade doesn't restart or change VMs.

To update the *VMs*, for example to a newer template, change the CloudInitConfig and
replace them: scale the VMNodePool up, move the work, and scale down. Scaling down removes
the newest VMs first, so for a full replacement create a second VMNodePool and delete the
first.

To upgrade Kubernetes on joined nodes, follow the
[kubeadm guide](https://kubernetes.io/docs/tasks/administer-cluster/kubeadm/upgrading-linux-nodes/).
The operator installs the control plane's minor version on new nodes, and never upgrades a
node that joined.

## Rotating credentials

- **Proxmox token.** Create a new token for the same user, update the Secret, and restart
  the operator: `kubectl -n proxmox-operator rollout restart deploy/proxmox-operator`. Then
  delete the old token.
- **SSH key.** Add the new public key to the hosts, replace the Secret, then remove the old
  key. The next run uses the new one.

## Pausing

To stop every change, for example during Proxmox maintenance:

```bash
kubectl -n proxmox-operator scale deploy/proxmox-operator --replicas=0
```

HostConfig Jobs that already started keep running. Scale back up to resume.
