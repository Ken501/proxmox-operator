# Configuration

## Helm values

Only `proxmox.url` and `proxmox.existingSecret` are required. The comments in the chart's
[values.yaml](../../charts/proxmox-operator/values.yaml) say more about each value, and why you
would change it. To see those of a published version:
`helm show values oci://ghcr.io/ken501/charts/proxmox-operator`.

| Value | Default | Meaning |
|---|---|---|
| `proxmox.url` | required | URL of the Proxmox VE API, for example `https://pve.example.com:8006` |
| `proxmox.fallbackURLs` | `[]` | other addresses of the same Proxmox cluster, for when that one [can't be used](../operations.md#when-a-proxmox-node-is-down) |
| `proxmox.existingSecret` | required | Secret in the release namespace with the keys `tokenID` and `tokenSecret` |
| `proxmox.caConfigMap` | `""` | ConfigMap whose `ca.crt` key holds the CA of the API's certificate |
| `proxmox.insecureSkipVerify` | `false` | turn off TLS verification; the operator says so in its log at every start |
| `proxmox.pool` | `proxmox-operator` | resource pool the operator creates its VMs in, and the only place it looks for them |
| `proxmox.vmidRange` | `""` | VMIDs for new VMs, `MIN-MAX` (for example `8000-8999`); empty uses Proxmox's next free VMID |
| `hostConfigs.image` | `docker.io/alpine/ansible:2.22.1@sha256:237b8fc11082f96eb3b99d50f3113400abf2dbf43c7c610cc125748a1e229a15` | Ansible image of the Jobs that run [HostConfigs](../concepts/hostconfig.md); it needs `ansible-playbook`, an OpenSSH client and a POSIX shell |
| `hostConfigs.allowedImages` | `[]` | other images that a HostConfig may choose with [`job.image`](../concepts/hostconfig.md#job). An entry that ends in `*` allows all images that begin so |
| `hostConfigs.imagePullPolicy` | `IfNotPresent` | when nodes download that image: `IfNotPresent`, `Always` or `Never` |
| `hostConfigs.imagePullSecrets` | `[]` | Secrets in the operator's namespace with the login of a private registry, for that image |
| `hostConfigs.resources` | `{}` | CPU and memory of those Jobs. See [How many VMs](../operations.md#how-many-vms) for what they need |
| `hostConfigs.kubeadmJoin` | `true` | allow `kubeadmJoin`, `k3sJoin` and `rke2Join`: grants creating and deleting Secrets in `kube-system` and reading `kube-public/cluster-info` |
| `hostConfigs.kubernetesPackages.url` | `""` | apt repository that joining hosts get Kubernetes from, instead of `pkgs.k8s.io`; see [`kubernetesPackages`](../concepts/hostconfig.md#kubernetespackages) |
| `hostConfigs.kubernetesPackages.key` | `""` | the public key it is signed with; when empty, hosts get it from the repository |
| `hostConfigs.images.pause` | `""` | image of the container that keeps a pod's network on joining hosts; empty is containerd's own |
| `hostConfigs.images.mirrors` | `[]` | servers that joining hosts ask first for images, each with `registry`, `url` and optionally `ca`; see [`images`](../concepts/hostconfig.md#images) |
| `hostConfigs.proxy.url` | `""` | HTTP proxy through which joining hosts download packages and pull images; see [`proxy`](../concepts/hostconfig.md#proxy) |
| `hostConfigs.proxy.noProxy` | `[]` | names, domains, IP addresses and networks that hosts reach without it |
| `hostConfigs.proxy.loginSecretName` | `""` | Secret in the operator's namespace with the keys `username` and `password`, for a proxy that needs a login |
| `kubernetesVersions.check` | `false` | look for new patch versions of Kubernetes on `pkgs.k8s.io`, for HostConfigs with [`versions.kubernetes: Latest`](../concepts/hostconfig.md#the-newest-patch-version) |
| `kubernetesVersions.interval` | `24h` | how often to look |
| `resyncPeriod` | `5m` | how often objects are checked against Proxmox again when nothing changed in Kubernetes |
| `maxNewVMs` | `3` | how many VMs of a VMNodePool are created and booted at the same time; use `1` on slow storage |
| `vmReadyTimeout` | `30m` | how long a VM may take, from its start, to report an address before it counts as `Failed` |
| `labelNodes` | `true` | keep the [labels](../concepts/vmnodepool.md#kubernetes) of VMs' Kubernetes nodes up to date, such as the Proxmox node a VM runs on, give the nodes a role, and annotate them with what their VMs were built from |
| `scaleForPendingPods` | `false` | allow VMNodePools with [`scaling.pendingPods`](../concepts/vmnodepool.md#scaling) to add VMs for pods that can't be scheduled; grants reading the pods of all namespaces |
| `checkAddresses` | `false` | power off a new VM that gets [an address the cluster already uses](../concepts/vmnodepool.md#addresses-that-are-taken); grants listing the Services of all namespaces |
| `buildTemplates` | `false` | allow [VMTemplates](../concepts/vmtemplate.md) to build VM templates from cloud images; the Proxmox token needs more rights for it |
| `drainNodes` | `true` | drain a VM's Kubernetes node before the VM is deleted, and delete the Node afterwards; `false` also removes the permissions for it, and then [empty nodes](../concepts/vmnodepool.md#empty-nodes) stay, and HostConfigs can't [drain](../concepts/hostconfig.md#moving-the-pods-away-first) |
| `drainTimeout` | `10m` | how long the pods may take to leave; then the VM is deleted anyway |
| `logLevel` | `info` | `error`, `info`, `debug` or `trace`; see [Logs](../operations.md#logs) |
| `logFormat` | `json` | `json`, or `console` for people reading it directly |
| `notifications.enabled` | `false` | send notifications to a webhook of a chat service or a program of yours; see [Notifications](../operations.md#notifications) |
| `notifications.type` | `discord` | the service: `discord`, `slack`, or `json` for [a program of yours](../operations.md#plain-json) |
| `notifications.existingSecret` | `""` | required when enabled, unless there are `webhooks`: Secret in the release namespace whose key `webhookURL` has the webhook's URL |
| `notifications.events` | `failures` | `failures`, or `all` to also hear about normal events |
| `notifications.format` | empty | how the messages look: `username`, `avatarURL`, `content`, `title` and `message`; see [Your own format](../operations.md#your-own-format) |
| `notifications.webhooks` | `[]` | [more places](../operations.md#more-than-one-webhook) to send notifications to, each with a `name`, `existingSecret`, `type`, `events` and `format` |
| `replicaCount` | `2` | operator replicas: one is active, the others wait; see [High availability](../operations.md#high-availability) |
| `podDisruptionBudget.enabled` | `true` | with more than one replica, let node drains stop only one at a time |
| `image.repository` | `ghcr.io/ken501/proxmox-operator` | the operator's image |
| `image.tag` | the chart's appVersion | image tag |
| `image.pullPolicy` | `IfNotPresent` | when nodes download it: `IfNotPresent`, `Always` or `Never` |
| `imagePullSecrets` | `[]` | Secrets with the login of a private registry, for the operator's image only |
| `nameOverride`, `fullnameOverride` | `""` | replace the chart's name, or the whole name, of the objects the chart creates |
| `serviceAccount.create` | `true` | create the ServiceAccount; with `false`, create it yourself and set its name |
| `serviceAccount.name` | release full name | name of the ServiceAccount |
| `serviceAccount.annotations` | `{}` | annotations for it |
| `serviceAccount.automountServiceAccountToken` | `false` | mount the token into every pod using the ServiceAccount; the operator's pod mounts it regardless |
| `podAnnotations`, `podLabels` | `{}` | added to the pod |
| `podSecurityContext.runAsUser` | `65532` | UID; `null` lets the platform choose |
| `podSecurityContext.runAsGroup` | `65532` | primary GID; `null` lets the platform choose |
| `podSecurityContext.fsGroup` | `65532` | GID of writable volumes; `null` lets the platform choose |
| `podSecurityContext.supplementalGroups` | `[]` | extra GIDs |
| `podSecurityContext` (rest) | `runAsNonRoot: true`, `RuntimeDefault` seccomp | see [Security](../security.md) |
| `securityContext` | non-root, not privileged, no privilege escalation, read-only root, drop ALL, `RuntimeDefault` seccomp | see [Security](../security.md) |
| `resources` | requests 50m CPU / 64Mi, limit 256Mi | CPU and memory of each replica; one that uses more than the memory limit is restarted |
| `priorityClassName` | `""` | PriorityClass of the pods, which decides what stays when a node is full |
| `nodeSelector` | none | where the operator **and the Jobs of HostConfigs** must run; see [Running on the control plane](#running-on-the-control-plane) |
| `tolerations` | the control plane's taint | taints that both accept |
| `affinity` | prefers the control plane; not on nodes labelled `pvekit.dev/vmnodepool` | keep the second rule if you change it: the operator must not run on a VM it manages |
| `networkPolicy.enabled` | `false` | create [NetworkPolicies](../security.md#network) for the operator and the Jobs of HostConfigs |
| `networkPolicy.kubernetesCIDRs` | `[]` | addresses of the control plane nodes; required when enabled |
| `networkPolicy.kubernetesPort` | `6443` | port of the API server on them |
| `networkPolicy.proxmoxCIDRs` | `[]` | addresses that `proxmox.url` and `proxmox.fallbackURLs` lead to; required when enabled |
| `networkPolicy.hostCIDRs` | `[]` | networks of the hosts that HostConfigs configure; when empty, the Jobs reach none |
| `networkPolicy.hostPorts` | `[22]` | their SSH ports |
| `networkPolicy.extraEgress`, `networkPolicy.extraJobEgress` | `[]` | more egress rules for the operator, and for the Jobs |
| `ui.enabled` | `false` | run the [web page](../guides/web-page.md) with a map of the Proxmox cluster |
| `ui.operatorResources` | `true` | show VMNodePools and HostConfigs too; the page's pod may then list them, nodes and events |
| `ui.existingSecret` | *required with `ui.enabled`* | Secret with `tokenID` and `tokenSecret` of a token that may only read; not the operator's |
| `ui.url` | *required with `ui.signIn.enabled`* | address of the page, such as `https://proxmox.example.com` |
| `ui.signIn.enabled` | `false` | let people [sign in](../guides/sign-in.md), and reach the page over the network |
| `ui.signIn.issuer` | *required without `dex.enabled`* | URL of your OpenID Connect provider |
| `ui.signIn.clientID` | *required without `dex.enabled`* | client ID of the page at your provider |
| `ui.signIn.existingSecret` | with `dex.enabled`: `proxmox-operator-dex-secrets` | Secret with the key `clientSecret` |
| `ui.signIn.allowedGroups` | *required* | groups that may see the page |
| `ui.signIn.scopes` | `[profile, groups]` | scopes to ask for besides `openid` |
| `ui.signIn.groupsClaim` | `groups` | claim that has the groups |
| `ui.signIn.caConfigMap` | `""` | ConfigMap with `ca.crt`, when a CA of your own signed the provider's certificate |
| `ui.actions.groups` | `[]` | groups that may also [take actions](../guides/web-page.md#let-people-take-actions); needs `ui.signIn` |
| `ui.actions.existingSecret` | `""` | Secret with another token, `tokenID` and `tokenSecret`, with which they can [start and stop VMs](../guides/web-page.md#start-and-stop-vms) |
| `ui.ingress.enabled` | `false` | create an Ingress for the host in `ui.url`; needs `ui.signIn` |
| `ui.ingress.className` | `""` | IngressClass; empty takes the cluster's default |
| `ui.ingress.annotations` | `{}` | annotations of the Ingress |
| `ui.ingress.tlsSecret` | `""` | Secret with the certificate; empty leaves it to the ingress controller |
| `ui.resources` | see `values.yaml` | CPU and memory of the page's pod |
| `dex.enabled` | `false` | deploy [Dex](../guides/sign-in.md) to sign people in to the web page; needs `ui.signIn.enabled` |
| `dex.config.connectors` | `[]` | services that people sign in with |
| `dex.config.enablePasswordDB`, `dex.config.staticPasswords` | `false`, `[]` | accounts with a password |
| `dex.*` | see `values.yaml` | every other value of [Dex's chart](https://github.com/dexidp/helm-charts/tree/master/charts/dex) |
| `networkPolicy.extraUIEgress`, `networkPolicy.extraDexEgress` | `[]` | more egress rules for the web page, and for Dex |
| `metrics.enabled` | `true` | serve Prometheus metrics and create a Service |
| `metrics.port` | `8080` | port the metrics are served on |
| `metrics.serviceMonitor.enabled` | `false` | create a ServiceMonitor (Prometheus Operator) |
| `metrics.serviceMonitor.interval` | `30s` | how often they are collected |
| `metrics.serviceMonitor.labels` | `{}` | labels your Prometheus selects ServiceMonitors by |
| `metrics.dashboard.enabled` | `false` | create a ConfigMap with a [Grafana dashboard](../operations.md#prometheus-and-grafana) |
| `metrics.dashboard.labels` | `grafana_dashboard: "1"` | labels Grafana's dashboard sidecar looks for |
| `metrics.dashboard.annotations` | `{}` | for example the sidecar's folder annotation |
| `metrics.prometheusRule.enabled` | `false` | create a PrometheusRule with alerts (Prometheus Operator) |
| `metrics.prometheusRule.labels` | `{}` | labels your Prometheus selects rules by |

The pod meets the Kubernetes **restricted** Pod Security Standard, with no host
network, PID, IPC or hostPath, and a read-only root file system; a small `emptyDir` at
`/tmp` holds cloud-init ISOs while they are built. [Security](../security.md) explains
each setting.

### Running on the control plane

The operator can't run on the nodes it creates, so by default it prefers the control plane,
and it and the Jobs of HostConfigs accept the control plane's taint. To allow no other nodes,
which is best when you will replace your other workers:

```yaml
nodeSelector:
  node-role.kubernetes.io/control-plane: ""
```

On k3s and RKE2 this label's value is `"true"`, not empty.

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `--metrics-bind-address` | `:8080` | Prometheus metrics address; `0` turns it off |
| `--health-probe-bind-address` | `:8081` | `/healthz` and `/readyz` |
| `--leader-elect` | `false` (the chart sets it) | elect a leader among replicas |
| `--proxmox-resync-period` | `5m` | see `resyncPeriod` |
| `--max-new-vms` | `3` | see `maxNewVMs` |
| `--label-nodes` | `true` | see `labelNodes` |
| `--scale-for-pending-pods` | `false` | see `scaleForPendingPods` |
| `--check-addresses` | `false` | see `checkAddresses` |
| `--build-templates` | `false` | see `buildTemplates` |
| `--drain-timeout` | `10m` | see `drainTimeout`; `0` is `drainNodes: false` |
| `--vm-ready-timeout` | `30m` | see `vmReadyTimeout` |
| `--proxmox-pool` | `proxmox-operator` | see `proxmox.pool` |
| `--vmid-range` | `""` | see `proxmox.vmidRange` |
| `--own-secrets` | `""` | Secrets that HostConfigs can't use, separated by commas; the chart passes the ones of the Proxmox token and the notifications |
| `--ansible-image` | `docker.io/alpine/ansible:2.22.1@sha256:237b8fc11082f96eb3b99d50f3113400abf2dbf43c7c610cc125748a1e229a15` | see `hostConfigs.image` |
| `--kubernetes-packages` | `{}` | see `hostConfigs.kubernetesPackages`, as JSON |
| `--proxy` | `{}` | see `hostConfigs.proxy`, as JSON |
| `--images` | `{}` | see `hostConfigs.images`, as JSON |
| `--job-pod` | `{}` | JSON object with the `imagePullPolicy`, `imagePullSecrets`, `resources` and `allowedImages` of HostConfig Jobs |
| `--job-scheduling` | `{}` | JSON object with the `nodeSelector` and `tolerations` of HostConfig Jobs; the chart passes its own |
| `--notifications-type` | `discord` | see `notifications.type` |
| `--notifications-events` | `failures` | see `notifications.events` |
| `--notifications-format` | `{}` | see `notifications.format`, as a JSON object |
| `--notifications-webhooks` | `[]` | see `notifications.webhooks`, as a JSON list without `existingSecret` |
| `--namespace` | `$POD_NAMESPACE` | the operator's namespace, where HostConfigs run |
| `--zap-log-level` | `info` | `error`, `info`, `debug` or `2` for `trace` |
| `--zap-encoder` | `json` | see `logFormat` |
| `--zap-stacktrace-level` | `panic` | level from which log lines have a stack trace |

## Environment variables

| Variable | Meaning |
|---|---|
| `POD_NAMESPACE` | the operator's namespace; the chart sets it |
| `NOTIFICATIONS_WEBHOOK_URL` | the webhook, a secret; empty sends no notifications to it |
| `NOTIFICATIONS_WEBHOOK_URL_0`, `_1`, … | the webhooks of `--notifications-webhooks`, in the same order |
| `PROXMOX_URL` | API URL |
| `PROXMOX_TOKEN_ID` | token ID, `user@realm!token` |
| `PROXMOX_TOKEN_SECRET` | token secret |
| `PROXMOX_CA_FILE` | PEM file of extra CAs to trust |
| `PROXMOX_INSECURE_SKIP_VERIFY` | `true` turns off TLS verification |

## Kubernetes permissions

The chart's ClusterRole lets the operator:

| Resource | Verbs | Why |
|---|---|---|
| `cloudinitconfigs`, `hostconfigs` | get, list, watch | read them |
| `vmnodepools` | get, list, watch, update | read node pools, add and remove the `pvekit.dev/vms` finalizer |
| `vmtemplates` | get, list, watch, update | read them, add and remove the `pvekit.dev/templates` finalizer |
| `vmnodepools/finalizers`, `hostconfigs/finalizers`, `vmtemplates/finalizers` | update | the same, and owning Jobs, where the API server checks it |
| `nodes` | get, list | whether a joined host's node is Ready, and the nodes of a pool's outdated VMs |
| `nodes` | patch | with `labelNodes` or `drainNodes`: the labels, role and annotations of the VMs' nodes, and cordoning them |
| `nodes` | delete | with `drainNodes`: delete the nodes of VMs that are gone |
| `pods` | list | with `drainNodes`: the pods on those nodes, and whether they are empty |
| `pods` | list, watch | with `scaleForPendingPods`: the pods that wait for a node, and what the pods on a pool's nodes leave free |
| `daemonsets` | list | with `scaleForPendingPods`: what a new VM would offer |
| `persistentvolumeclaims`, `persistentvolumes` | get | with `scaleForPendingPods`: whether a waiting pod's volumes are tied to a node |
| `storageclasses` | get | with `scaleForPendingPods`: whether a volume is only created once its pod has a node, and for which nodes |
| `services` | list | with `checkAddresses`: the addresses that are taken |
| `pods/eviction` | create | with `drainNodes`: evict them, also before a HostConfig with `rollout.drain` changes a host |
| `cloudinitconfigs/status`, `vmnodepools/status`, `hostconfigs/status`, `vmtemplates/status` | get, patch, update | report status |
| `events` (core and `events.k8s.io`) | create, patch | the node pool's events |
| the `kube-system` namespace only | get | its UID identifies the cluster in VM descriptions |

Roles add, in one namespace each:

| Namespace | Resource | Verbs | Why |
|---|---|---|---|
| the operator's | `leases` | get, create, update | leader election |
| the operator's | `jobs` | get, list, watch, create, delete | HostConfig runs |
| the operator's | `pods` | list | each run's result |
| the operator's | `secrets` | get, create, delete | SSH keys and variables; each run's files |
| the operator's | `configmaps` | get | playbooks |
| `kube-system` | `secrets` | create, delete | bootstrap tokens, with `hostConfigs.kubeadmJoin` |
| `kube-public` | `configmaps` (`cluster-info`) | get | API server address and CA, with `hostConfigs.kubeadmJoin` |
