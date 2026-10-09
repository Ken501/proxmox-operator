# Security

proxmox-operator holds an API token that can create and destroy VMs, so it is built to
run with as little access as possible on both sides: in Kubernetes and in Proxmox.

## The operator's pod

With the chart's defaults the pod meets the Kubernetes
[**restricted** Pod Security Standard](https://kubernetes.io/docs/concepts/security/pod-security-standards/#restricted),
the strictest one. The chart's tests check this against a real API server that enforces
it.

| Setting | Default | Why |
|---|---|---|
| `runAsNonRoot` | `true` (pod and container) | the process never runs as root |
| `runAsUser` / `runAsGroup` | `65532` / `65532` | distroless's `nonroot` user; any UID works (below) |
| `fsGroup` | `65532` | owns the pod's writable volumes |
| `allowPrivilegeEscalation` | `false` | no setuid, no gaining privileges |
| `privileged` | `false` | no access to host devices |
| `capabilities.drop` | `ALL` | no Linux capabilities at all |
| `readOnlyRootFilesystem` | `true` | the image can't be changed at run time; only the `emptyDir` at `/tmp`, where cloud-init ISOs are built, is writable |
| `seccompProfile` | `RuntimeDefault` (pod and container) | the container runtime's syscall filter |
| `hostNetwork`, `hostPID`, `hostIPC` | `false` | no access to the node's network, processes or IPC |
| volumes | no `hostPath` | nothing of the node's file system is mounted |
| `enableServiceLinks` | `false` | no environment variables about other Services |
| ServiceAccount token | mounted in the operator's pod only | the ServiceAccount sets `automountServiceAccountToken: false`; the pod opts in because it calls the API |

The image is `distroless/static`: one statically linked binary, read-only and
executable by any user, with no shell or package manager.

### Enforcing the standard on the namespace

Label the namespace before installing, so Kubernetes refuses any pod in it that breaks
the standard, including a misconfigured operator:

```bash
kubectl create namespace proxmox-operator
kubectl label namespace proxmox-operator \
  pod-security.kubernetes.io/enforce=restricted \
  pod-security.kubernetes.io/enforce-version=latest
```

### Running as another UID and GID

The operator works as any non-root user. Set the IDs your cluster's policy requires:

```yaml
podSecurityContext:
  runAsUser: 1000
  runAsGroup: 1000
  fsGroup: 1000
  supplementalGroups: [2000]
```

On platforms that assign IDs themselves (OpenShift's `restricted-v2` SCC), unset them
and keep `runAsNonRoot`:

```bash
helm install ... \
  --set podSecurityContext.runAsUser=null \
  --set podSecurityContext.runAsGroup=null \
  --set podSecurityContext.fsGroup=null
```

Only loosen `securityContext` or `podSecurityContext` if your platform requires it;
nothing in the operator needs more.

## Kubernetes permissions

The ClusterRole is listed in [Configuration → Kubernetes permissions](reference/configuration.md#kubernetes-permissions).
It grants the operator's own resources, Events, and `get` on the `kube-system`
namespace only (by name); leader election uses a Role in the operator's namespace.
Nothing grants Secrets, Pods or Nodes until a feature needs them, and the release notes
say when one does.

## The Proxmox token

- **Least privilege.** [Prepare Proxmox](getting-started/proxmox-setup.md) gives the
  token VM rights inside one resource pool only, clone rights on the templates, space on
  one disk storage, a dedicated ISO storage and one bridge or VLAN.
- **Kept out of Helm.** The chart only references a Secret you create
  (`proxmox.existingSecret`), so the token never appears in values, release history or
  rendered manifests. Use your secret manager (Sealed Secrets, External Secrets, SOPS).
- **Verified TLS.** The operator checks Proxmox's certificate. For a self-signed
  certificate, give it the CA (`proxmox.caConfigMap`) rather than turning verification
  off.
- **Guest agent.** Reading addresses needs `VM.GuestAgent.Audit` on Proxmox VE 9
  (informational commands only) or `VM.Monitor` on 8, which also allows the agent's
  `exec` and file commands. Either is granted on the operator's pool only, whose VMs the
  token can already rebuild with any cloud-init, so neither adds reach.
- **Ownership.** The operator only changes and deletes VMs whose description names its
  cluster and one of its node pools, inside its resource pool.

## Cloud-init data

`userData` is stored in the CloudInitConfig and in each VM's ISO on Proxmox, both
readable by their administrators: don't put secrets in it.

## Reporting a vulnerability

Please report vulnerabilities privately through
[GitHub security advisories](https://github.com/Ken501/proxmox-operator/security/advisories/new),
not in a public issue.
