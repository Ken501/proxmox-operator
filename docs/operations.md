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
kubectl get vmtemplates,cloudinitconfigs,vmnodepools,hostconfigs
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

The operator serves Prometheus metrics on the port `metrics` of its Service. Its own:

| Metric | Meaning |
|---|---|
| `proxmox_operator_resource_ready{kind,name,reason}` | 1 when the resource's `Ready` condition is True, else 0; `reason` is the condition's |
| `proxmox_operator_vms{vmnodepool,phase}` | VMs by phase |
| `proxmox_operator_vms_desired{vmnodepool}` | VMs the pool should have: `spec.replicas`, or more when pending pods needed them |
| `proxmox_operator_vms_outdated{vmnodepool}` | VMs built from an [older configuration or template](concepts/vmnodepool.md#outdated-vms) |
| `proxmox_operator_vms_cpu_cores{vmnodepool}`, `proxmox_operator_vms_memory_bytes{vmnodepool}` | what the VMs have in total |
| `proxmox_operator_vm_created_timestamp_seconds{vmnodepool,vm,vmid,proxmox_node,phase}` | one series per VM: when it was created |
| `proxmox_operator_vm_ready_seconds{vmnodepool}` | histogram: time from a VM's creation until it's Ready |
| `proxmox_operator_vm_create_failures_total{vmnodepool}` | VMs that couldn't be cloned |
| `proxmox_operator_vm_repairs_total{vmnodepool,action}` | [unhealthy VMs](concepts/vmnodepool.md#unhealthy-vms) that were repaired; `action` is `restart`, `replace`, or `failover` for VMs of an [offline Proxmox node](concepts/vmnodepool.md#proxmox-nodes-that-fail) |
| `proxmox_operator_hosts{hostconfig,state}` | a HostConfig's hosts by state |
| `proxmox_operator_host_runs_total{hostconfig,result}` | hosts configured, by result: `ok`, `failed`, `unreachable`, or `none` when the run left no result |
| `proxmox_operator_proxmox_request_duration_seconds{method,code}` | histogram: Proxmox requests; `code` is `none` without an answer |
| `proxmox_operator_notifications_total{webhook, result}` | notifications to a webhook: `sent`, `failed`, or `dropped` when too many were waiting. `webhook` is its name, or `default` |
| `proxmox_operator_build_info{version}` | always 1 |

With more than one replica, only the leader reports the resources. The operator also serves
the metrics of the Go process and of
[controller-runtime](https://book.kubebuilder.io/reference/metrics-reference), such as
`controller_runtime_reconcile_errors_total{controller}`, where `controller` is
`cloudinitconfig`, `vmnodepool` or `hostconfig`.

### Prometheus and Grafana

With kube-prometheus-stack, these Helm values are all it takes:

```yaml
metrics:
  serviceMonitor:
    enabled: true
  dashboard:
    enabled: true
  prometheusRule:
    enabled: true
```

- **`serviceMonitor`** makes Prometheus scrape the operator. If your Prometheus selects
  ServiceMonitors by label, add it under `serviceMonitor.labels`; the same goes for
  `prometheusRule.labels`.
- **`dashboard`** creates a ConfigMap that Grafana's dashboard sidecar picks up. Without the
  sidecar, import
  [the JSON file](../charts/proxmox-operator/dashboards/proxmox-operator.json) by hand. It has
  what isn't Ready and why, the VMs, HostConfigs, Proxmox requests and, with a Loki data
  source, the log. The log panels expect the labels `namespace` and `container`.
- **`prometheusRule`** adds three alerts: a resource that isn't Ready for an hour, Proxmox
  that doesn't answer or refuses the token, and a controller that keeps failing.

### Grafana Alloy

Alloy reads the same ServiceMonitor:

```alloy
prometheus.operator.servicemonitors "proxmox_operator" {
  namespaces = ["proxmox-operator"]
  forward_to = [prometheus.remote_write.default.receiver]
}
```

`prometheus.remote_write.default` stands for the component that sends metrics to your
Prometheus or Mimir. Don't let both Prometheus and Alloy scrape the operator, or everything
counts twice. For the logs, any Alloy setup that collects pod logs works; see [Logs](#logs).

### Notifications

The operator can send its events to a channel in Discord or Slack, or as [plain JSON](#plain-json) to a
program of yours, through a webhook. To set it up:

1. Create a webhook and copy its URL. Whoever has the URL can post in the channel, so treat it as a
   password.
   - **Discord:** open the channel's settings, then **Integrations → Webhooks**.
   - **Slack:** create an [app](https://api.slack.com/apps) in your workspace, turn on **Incoming Webhooks** in
     it, and add a webhook for the channel.
2. Put it in a Secret in the operator's namespace. This reads it from the prompt, so that it
   doesn't end up in your shell's history:

   ```bash
   read -rs URL && kubectl -n proxmox-operator create secret generic notifications \
     --from-literal=webhookURL="$URL"; unset URL
   ```

3. Set the Helm values:

   ```yaml
   notifications:
     enabled: true
     type: discord   # or slack, or json
     existingSecret: notifications
     events: failures
   ```

- **`failures`** sends warnings: a VM that couldn't be created, failed or disappeared, a
  HostConfig run that failed, and Proxmox or one of its nodes that can't be reached.
- **`all`** also sends normal events, such as a VM that is being created, is Ready or was
  deleted, a node that is drained, and runs that start and succeed.

The messages have the names and addresses of your VMs and Proxmox's error messages, so use a
channel that only the right people can read. In Discord, `?thread_id=<ID>` at the end of the URL sends them to a
thread.

Up to ten events that happen together share a message, or up to 50 with `json`. The same warning is sent at most once
an hour, and an object gets at most five different ones for the same reason in that time. A
slow or failing webhook never holds up the operator: it tries a message up to four times, then
logs an error. After a changed Secret, restart the operator:
`kubectl -n proxmox-operator rollout restart deployment proxmox-operator`.

#### More than one webhook

`webhooks` sends notifications to more places, for example failures to a channel that people watch and everything to
another one:

```yaml
notifications:
  enabled: true
  type: slack
  existingSecret: notifications
  webhooks:
    - name: everything
      type: slack
      existingSecret: notifications-all
      events: all
    - name: own-program
      type: json
      existingSecret: notifications-program
```

Each needs a `name` and a Secret like the one above, which has its URL under `webhookURL`. `type`, `events` and `format` mean the same as
above; without them, it is Discord, `failures` and the default format, whatever the first webhook has. You can also
leave out the first one and have only a list.

Each webhook has a queue of its own, so a slow or broken one doesn't hold up the others. Its name is in the
operator's log and in the metric `proxmox_operator_notifications_total`.

#### Plain JSON

With `type: json`, the operator posts to any URL that takes JSON, for example a workflow in n8n:

```json
{
  "notifications": [
    {
      "kind": "VMNodePool",
      "name": "workers",
      "reason": "CreateFailed",
      "warning": true,
      "time": "2026-01-31T12:00:00Z",
      "title": "VMNodePool workers: CreateFailed",
      "message": "what happened"
    }
  ]
}
```

An answer from 200 to 299 means that the message arrived. With 429 or from 500, the operator tries again. Later
releases may add fields.

- **Use `https://`.** `http://` works too, but then the network can read the messages and the URL. Only use it for a
  service in the same cluster.
- **For a login,** put it in the URL, as in `https://USER:PASSWORD@example.com/hook`. The operator sends it as HTTP
  basic authentication.
- **With the chart's NetworkPolicy,** only port 443 is open. Allow another one with `networkPolicy.extraEgress`.

#### Your own format

The messages need no settings: each notification has the object and the reason as its title,
what happened below it, and is marked red for warnings and green for normal events. To change that,
set any of these:

```yaml
notifications:
  enabled: true
  existingSecret: notifications
  format:
    username: Proxmox VMs
    avatarURL: https://example.com/picture.png
    content: "<@&123456789012345678>"
    title: "{{ if .Warning }}Problem{{ else }}Info{{ end }}: {{ .Name }}"
    message: "**{{ .Reason }}**: {{ .Message }}"
```

- **`username`** and **`avatarURL`** replace the name and picture you gave the webhook in
  Discord. Slack doesn't allow that: there, set them in the app.
- **`content`** is text above every message. It can mention people, who then get a notification: a role
  (`<@&ROLE_ID>`) in Discord, a user group (`<!subteam^GROUP_ID>`) in Slack, or a person (`<@USER_ID>`) in both. What the
  operator reports can't mention anyone.
- **`title`** and **`message`** are [Go templates](https://pkg.go.dev/text/template), and
  the formatting of Discord or Slack works in `message`. The fields are `.Kind`, `.Name`, `.Reason`,
  `.Message`, `.Warning` and `.Time`. Long ones are cut off: titles after 150 characters, and
  messages after 400 in Discord and 1000 in Slack. With `json`, it's 500 and 4000.

With a mistake in a template, the operator logs an error and uses the default format.

Notifications come from the operator, so they stop when it's down. For that, use an alert in
[Prometheus](#prometheus-and-grafana).

### Conditions

A resource can be not Ready without an error, for example with a wrong template name, so
also look at the conditions. `kubectl wait` works on them:

```bash
kubectl wait vmnodepool/workers --for=condition=Ready --timeout=30m
```

## High availability

The operator runs as two replicas: one is active, the other waits. The active one holds the
Lease `proxmox-operator.pvekit.dev`.

| What happens | The other replica takes over |
|---|---|
| The active pod is stopped: an update, a drained node, `kubectl delete pod` | within a few seconds, as it gives up the Lease |
| Its node or process dies | after about 15 seconds, when the Lease has expired |

The new one goes on where the other stopped, also in the middle of creating a VM: each VM is
recorded in the VMNodePool's status before it's cloned, so none is created twice. While no
replica runs, your VMs and nodes keep working: only changes and repairs wait.

The chart spreads the replicas over different nodes and prefers the control plane. With two
control plane nodes, each gets one. With a single one, both may run there, which helps
against a crash, but not when the node is down. A PodDisruptionBudget keeps one running
while nodes are drained. To see where they run, and which one is active:

```bash
kubectl -n proxmox-operator get pods -o wide -l app.kubernetes.io/name=proxmox-operator
kubectl -n proxmox-operator get lease proxmox-operator.pvekit.dev -o jsonpath='{.spec.holderIdentity}'
```

For production:

- Give Kubernetes and Proxmox at least two nodes each, and put the control plane VMs on
  different Proxmox nodes. Otherwise both replicas go down together.
- Give the operator [more than one address](#when-a-proxmox-node-is-down) of the Proxmox cluster.
- Make sure the operator always runs on the control plane, with
  [`nodeSelector`](reference/configuration.md#running-on-the-control-plane).
- Turn on the [alerts](#prometheus-and-grafana).

A HostConfig's Job runs on its own: it goes on when the active replica changes.

### When a Proxmox node is down

`proxmox.url` is usually one node of the Proxmox cluster. While that node is down, the operator
can't manage the VMs on the others either. Name the other nodes as well:

```yaml
proxmox:
  url: https://pve1.example.com:8006
  fallbackURLs:
    - https://pve2.example.com:8006
    - https://pve3.example.com:8006
```

Before a request, the operator checks the address if the last check is more than 30 seconds ago, or
if a request got no answer. It goes on with the next one when the current one

- doesn't answer within 10 seconds, or answers with a server error,
- or reaches less than half of the cluster's nodes. Such a node only knows how things were.

It stays with the new address when the old one is back. The log has a line with the reason, "using
another address of the Proxmox VE API".

A change that got no answer isn't sent again, as Proxmox may have made it. The operator looks at
what is there first, as it always does.

All addresses must belong to the same Proxmox cluster, accept the same token, and have a
certificate that the operator trusts. An address is refused when none of its nodes has a known
name. The operator doesn't look for other nodes by itself. A load balancer or a virtual address in
front of the nodes works too, with `proxmox.url` alone.

## How many VMs

The default resources are enough for far more VMs than most clusters have. In a simulation with
the real operator, 2,000 VMs in 10 pools needed 65 MiB of memory; the limit is 256 MiB.

What takes time is Proxmox's answers. Every `resyncPeriod` (5 minutes), the operator makes about
two requests for each VM, five at a time. Pools are checked one after another:

| VMs | Proxmox answers in | Time for all pools |
|---|---|---|
| 5 pools of 100 | 0.14 s | 30 s |
| 10 pools of 200 | 0.14 s | 2 min |
| 5 pools of 20 | 2 s | 1 min 40 s |
| 5 pools of 100 | 2 s | 7 min |

When this takes longer than `resyncPeriod`, nothing breaks, but changes wait longer. Raise
`resyncPeriod` then. The metric `proxmox_operator_proxmox_request_duration_seconds` shows how fast
your Proxmox answers.

A HostConfig's run needs memory too, on the node where its pod is: about 100 MiB for a few hosts,
and up to about 550 MiB for 20 or more, plus what your playbooks need.

**One pool can have about 1,000 VMs.** Its status lists them all, and etcd takes objects of up to
1.5 MB by default. That is calculated, not tried. For more VMs, use several pools.

Creating, configuring and deleting many VMs at once takes this long, when Proxmox answers in
0.14 s, a clone and a boot take 20 s each, and Proxmox destroys a VM in 2 s:

| What | Time |
|---|---|
| create 50 VMs in one pool, with `maxNewVMs: 3` (the default) | 21 min |
| create 50 VMs in one pool, with `maxNewVMs: 20` | 5 min |
| create 100 VMs in one pool, with `maxNewVMs: 50` | 8 min |
| configure 40 hosts, with a playbook that takes 1 min 12 s | 2 min 13 s |
| delete a pool of 100 VMs | 6 min |

- `maxNewVMs` counts for each pool: five pools create five times as many at once. Raise it only as
  far as your storage can clone at the same time.
- VMs on the same storage are deleted one after another, so slow storage decides how long that
  takes.

All of these figures are from simulated VMs. On real clusters, the operator has only been tested
with a few VMs at a time.

## Backup and restore

Keep your CloudInitConfigs, VMNodePools and HostConfigs in Git. Nothing else is needed to
rebuild them:

- **VMs** are found again in Proxmox by their description, and adopted. This only works in
  the *same* cluster, identified by the UID of its `kube-system` namespace. A rebuilt
  cluster has a new UID, so it leaves the old VMs alone and creates new ones.
- **VMNodePools** restored without their status find their VMs in Proxmox again. A node that was cordoned
  because its VM was about to be deleted or replaced is uncordoned, and the pool decides anew.
  A pool that [scales with the pods](concepts/vmnodepool.md#scaling-for-pending-pods) keeps all the VMs that it finds, up to
  `limits.maxVMs`. Those that no pod uses go again as usual.
- **HostConfigs** restored without their status run once more on every host. Hosts that
  joined are left alone, and your playbooks run again.
- **Secrets** (the Proxmox token, SSH keys) need your own backup. Include
  `proxmox-operator-hash-key` when you restore HostConfigs with their status: without it, they
  run once more on every host. It is also the key of the
  [hashes that show which VMs are built alike](concepts/vmnodepool.md#kubernetes).

The operator doesn't back up the VMs' disks.

## Upgrades

See [Upgrading](getting-started/installation.md#upgrading). Read the release notes first,
and apply the CRDs before the chart. An upgrade doesn't restart or change VMs.

To update the *VMs*, for example to a newer template, change the CloudInitConfig.
`kubectl get vmnodepools -o wide` shows how many VMs are then
[outdated](concepts/vmnodepool.md#outdated-vms). With `disruption.outdated: Replace`, the operator
[replaces them](concepts/vmnodepool.md#replacing-them) one at a time. To choose which ones
and when, [name them](concepts/vmnodepool.md#replacing-one-vm).

Before you upgrade Kubernetes, check that the operator is
[tested with the new version](getting-started/installation.md#kubernetes-versions).

To upgrade Kubernetes on joined nodes, follow the
[kubeadm guide](https://kubernetes.io/docs/tasks/administer-cluster/kubeadm/upgrading-linux-nodes/).
The operator installs the control plane's minor version on new nodes, and never upgrades a
node that joined. It can replace the VMs of a VMNodePool instead, one at a time: set
[`kubeadmJoin.versions.kubernetes: Cluster`](concepts/hostconfig.md#versions) and
[`disruption.outdated: Replace`](concepts/vmnodepool.md#replacing-them). With
[`Latest`](concepts/hostconfig.md#the-newest-patch-version), nodes also get new patch versions.

## Rotating credentials

- **Proxmox token.** Create a new token for the same user, update the Secret, and restart
  the operator: `kubectl -n proxmox-operator rollout restart deploy/proxmox-operator`. Then
  delete the old token.
- **SSH key.** Add the new public key to the hosts, replace the Secret, then remove the old
  key. The next run uses the new one.

## Pausing

To work on something without the operator repairing it meanwhile, pause the resource:

```bash
kubectl annotate vmnodepool workers pvekit.dev/paused=true
```

The operator then only watches it and keeps its status up to date, with the reason `Paused` in
the `Ready` condition. To resume, remove the annotation:

```bash
kubectl annotate vmnodepool workers pvekit.dev/paused-
```

Any value except `false` pauses. A check that has already begun is finished first, so wait for
the reason `Paused` before you start. What pausing means for each resource:

| Resource | While it is paused |
|---|---|
| VMNodePool | No VM is created, configured, started, drained or deleted, and no node is labelled or deleted. VMs you power off stay off. Tasks that already run in Proxmox go on. If you delete the node pool, it waits with its VMs until you resume it |
| HostConfig | No new Job starts. One that runs goes on, and its result is recorded. If you delete the HostConfig, its Jobs are deleted at once |
| CloudInitConfig | The node pools that use it create and configure no VMs, and don't start VMs that are powered off. They still delete VMs, and their `Ready` condition says why they wait |

Pausing a VMNodePool doesn't pause its HostConfig, or the other way round. The alert
`ProxmoxOperatorResourceNotReady` ignores paused resources, and a paused VMNodePool sends no
warnings about VMs that fail or are deleted.

Before you update or shut down a single Proxmox node, let the operator
[move its VMs away](concepts/vmnodepool.md#emptying-a-proxmox-node). It has to run for that.

To stop every change of every resource, for example while all of Proxmox is being worked on, stop the operator:

```bash
kubectl -n proxmox-operator scale deploy/proxmox-operator --replicas=0
```

HostConfig Jobs that already started keep running. Scale back up to resume.
