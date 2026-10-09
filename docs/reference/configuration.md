# Configuration

## Helm values

The chart's [values.yaml](../../charts/proxmox-operator/values.yaml) has the defaults.

| Value | Default | Meaning |
|---|---|---|
| `proxmox.url` | required | URL of the Proxmox VE API, for example `https://pve.example.com:8006` |
| `proxmox.existingSecret` | required | Secret in the release namespace with the keys `tokenID` and `tokenSecret` |
| `proxmox.caConfigMap` | `""` | ConfigMap whose `ca.crt` key holds the CA of the API's certificate |
| `proxmox.insecureSkipVerify` | `false` | turn off TLS verification |
| `resyncPeriod` | `5m` | how often objects are checked against Proxmox again when nothing changed in Kubernetes |
| `logLevel` | `info` | `debug`, `info` or `error` |
| `replicaCount` | `1` | operator replicas; one leader acts, the others wait |
| `image.repository` | `ghcr.io/ken501/proxmox-operator` | image |
| `image.tag` | the chart's appVersion | image tag |
| `image.pullPolicy` | `IfNotPresent` | |
| `imagePullSecrets` | `[]` | |
| `serviceAccount.create` | `true` | create the ServiceAccount |
| `serviceAccount.name` | release full name | |
| `serviceAccount.annotations` | `{}` | |
| `serviceAccount.automountServiceAccountToken` | `false` | mount the token into every pod using the ServiceAccount; the operator's pod mounts it regardless |
| `podAnnotations`, `podLabels` | `{}` | added to the pod |
| `podSecurityContext.runAsUser` | `65532` | UID; `null` lets the platform choose |
| `podSecurityContext.runAsGroup` | `65532` | primary GID; `null` lets the platform choose |
| `podSecurityContext.fsGroup` | `65532` | GID of writable volumes; `null` lets the platform choose |
| `podSecurityContext.supplementalGroups` | `[]` | extra GIDs |
| `podSecurityContext` (rest) | `runAsNonRoot: true`, `RuntimeDefault` seccomp | |
| `securityContext` | non-root, not privileged, no privilege escalation, read-only root, drop ALL, `RuntimeDefault` seccomp | see [Security](../security.md) |
| `resources` | requests 50m CPU / 64Mi, limit 256Mi | |
| `priorityClassName` | `""` | |
| `nodeSelector`, `tolerations` | none | |
| `affinity` | not on nodes labelled `pvekit.dev/vmnodepool` | keep this rule if you change it: the operator must not run on a VM it manages |
| `metrics.enabled` | `true` | serve Prometheus metrics and create a Service |
| `metrics.port` | `8080` | |
| `metrics.serviceMonitor.enabled` | `false` | create a ServiceMonitor (Prometheus Operator) |
| `metrics.serviceMonitor.interval` | `30s` | |
| `metrics.serviceMonitor.labels` | `{}` | labels your Prometheus selects ServiceMonitors by |

The pod meets the Kubernetes **restricted** Pod Security Standard, with no host
network, PID, IPC or hostPath; [Security](../security.md) explains each setting.

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `--metrics-bind-address` | `:8080` | Prometheus metrics address; `0` turns it off |
| `--health-probe-bind-address` | `:8081` | `/healthz` and `/readyz` |
| `--leader-elect` | `false` (the chart sets it) | elect a leader among replicas |
| `--proxmox-resync-period` | `5m` | see `resyncPeriod` |
| `--zap-log-level` | `info` | log level |
| `--zap-devel` | `false` | human-readable development logs |

## Environment variables

| Variable | Meaning |
|---|---|
| `PROXMOX_URL` | API URL |
| `PROXMOX_TOKEN_ID` | token ID, `user@realm!token` |
| `PROXMOX_TOKEN_SECRET` | token secret |
| `PROXMOX_CA_FILE` | PEM file of extra CAs to trust |
| `PROXMOX_INSECURE_SKIP_VERIFY` | `true` turns off TLS verification |

## Kubernetes permissions

The chart's ClusterRole lets the operator read CloudInitConfigs and VMNodePools, write
their status, and create Events; a Role in its namespace covers the leader-election
Lease. Later features add what they need (Nodes, Pods, bootstrap token Secrets), and
the release notes say so.
