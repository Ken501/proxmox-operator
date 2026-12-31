# Security

proxmox-operator holds an API token that can create and destroy VMs, so it is built to
run with as little access as possible on both sides: in Kubernetes and in Proxmox.

## Who can do what

The operator connects two systems and configures machines as root, so a mistake in who may use
it matters more than one in most controllers. This is what each party can reach, what stops
them, and what is left to you.

| Someone who | can | can't | You |
|---|---|---|---|
| may write **HostConfigs** | become root on every host whose SSH key is in the operator's namespace, and read the other Secrets there | read the Proxmox token or the webhook that way, or run an image that `hostConfigs.allowedImages` doesn't have | grant it to cluster administrators only |
| may write **CloudInitConfigs** | run commands as root on every new VM built from one, and use every storage and network the token may use | change VMs that already run | grant it to people who may be root on those VMs |
| may write **VMNodePools** | create VMs until Proxmox is full, and delete the VMs of any pool | choose a VM or node that isn't the operator's: a node with the same name is left alone | set the token's rights to what you can spare; `limits` in a pool only guard against mistakes, since the same person can change them |
| may write **VMTemplates** (with `buildTemplates`) | make a Proxmox node open an `https` URL, also one inside your network, and decide what new VMs start from | use an image that doesn't match the checksum | grant it to as few people as HostConfigs |
| may create **pods**, in any namespace (with `scaleForPendingPods`) | make pools with `pendingPods` grow up to their `limits.maxVMs`, and keep those VMs, for example with the annotation `pvekit.dev/do-not-disrupt` or a PodDisruptionBudget | get more VMs than `maxVMs`, or VMs of a pool without `pendingPods` | set `maxVMs` to what you can spare, and limit what a namespace may request with a [ResourceQuota](https://kubernetes.io/docs/concepts/policy/resource-quotas/) |
| is **root in a VM** | report wrong addresses for it, and see everything a HostConfig sends to it, such as files, variables and, while it joins, a bootstrap token | have another machine configured in its place, or fill the operator's memory with its answers | don't give one VM secrets that another one's users mustn't have |
| is **on the network** between the operator and Proxmox, or the hosts | nothing against Proxmox while its certificate is checked; pose as a host whose key is neither in `ssh.knownHosts` nor learned from Proxmox | read or change the connection to a host with a known key | keep `insecureSkipVerify` off, and set `knownHosts` |
| can write to the **ISO storage** | become root on every VM that boots with one of its ISOs, also one that has run before: cloud-init runs again when the instance ID changes | | use a storage only for this, as in [the installation](getting-started/installation.md#1-create-the-proxmox-token) |
| administers **Proxmox** | everything on the VMs: their disks, consoles and memory | | trust them as you trust the VMs' administrators |
| takes over the **operator** itself, or its ServiceAccount | use the Proxmox token and the SSH keys, evict pods and delete nodes in the whole cluster, delete Secrets in `kube-system`, and create bootstrap tokens, with which a machine can join as a node | read Secrets of other namespaces directly; as a node, it could read those of the pods that run there | treat its namespace like the control plane: few people, no other workloads |

A bootstrap token is the most valuable thing a VM gets to see. Whoever has it can join a machine
of their own to the cluster until the run ends or the token expires. Don't join VMs whose users
you don't trust to be nodes.

**Not covered.** The operator doesn't watch what happens inside a VM after its run, doesn't
separate tenants from each other (all its resources are cluster-wide), and doesn't protect
against someone who is already an administrator of the cluster or of Proxmox.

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
It grants the operator's own resources, Events, reading Nodes, and `get` on the
`kube-system` namespace only (by name). To label the nodes of its VMs, and to drain and
delete them with their VMs, it may also change and delete Nodes, list pods and evict them, in
the whole cluster: RBAC can't limit that to its own nodes, but the operator only touches nodes
labelled `pvekit.dev/vmnodepool`. Set `drainNodes=false` and `labelNodes=false` to drop these
permissions. With `scaleForPendingPods`, which is off by default, it may also read all pods,
DaemonSets, volumes and StorageClasses of the cluster. Pods can have passwords in their environment
variables; the operator drops those as soon as it reads a pod, and doesn't log or store them. With
`checkAddresses`, also off by default, it may list all Services. Everything else is
a Role in one namespace:

- in the operator's namespace: leader election, and what HostConfigs need (Jobs, their
  pods, Secrets and ConfigMaps);
- in `kube-system`: creating and deleting Secrets, for bootstrap tokens, but not reading
  them;
- in `kube-public`: reading the ConfigMap `cluster-info`.

Set the Helm value `hostConfigs.kubeadmJoin=false` to drop the last two if you don't join
hosts.

> Deleting Secrets in `kube-system` can't be limited to bootstrap tokens with RBAC. The
> operator only deletes tokens it created.

## HostConfig

A [HostConfig](concepts/hostconfig.md) runs commands as root on other machines.

- **Who may create one.** Anyone who can create or change HostConfigs is root on every
  host whose SSH key is in the operator's namespace. They can also read the Secrets there, by
  naming them as a file or variables. The operator only refuses the ones it runs with itself:
  the Proxmox token and the notifications' webhook. Keep other Secrets out of that namespace,
  and grant HostConfigs to cluster administrators only. No built-in role includes them.
- **The Job's pod** meets the restricted Pod Security Standard: UID and GID 65532, a
  read-only root file system, no capabilities, and no Kubernetes API token.
- **Keys.** The SSH private key is mounted into the Job's pod from your Secret; the
  operator doesn't copy it or log it.
- **Host keys.** For VMs of a VMNodePool, the operator learns the SSH host keys through
  Proxmox and accepts no others, if its token may read them (see the permissions below). For
  machines you list yourself, any host key is accepted without `ssh.knownHosts`. An attacker who can
  redirect the connection could then receive the playbooks, their variables and the
  bootstrap token. Set `knownHosts` on networks you don't trust.
- **The right VM.** A VM reports its own address. Before a run changes a VM of a VMNodePool, it
  checks that the machine at that address has the VM's cloud-init instance ID, so it never
  configures another machine. This doesn't replace `knownHosts` for machines you list yourself.
- **Bootstrap tokens.** Each run gets its own. It expires five minutes after the run's
  `timeout` and is deleted when the run ends. The hosts check the cluster's CA by its hash.
- **Logs.** Ansible's output stays in the Job's log for a day. Set `no_log: true` on tasks
  that handle secrets.

## Network

The operator only needs the Kubernetes API, Proxmox and DNS, plus the webhook when notifications
are on, and `pkgs.k8s.io` when `kubernetesVersions.check` is. The Jobs of HostConfigs only need DNS and the hosts over SSH. The chart can enforce that
with NetworkPolicies:

```yaml
networkPolicy:
  enabled: true
  kubernetesCIDRs: [192.0.2.10/32, 192.0.2.11/32]
  proxmoxCIDRs: [192.0.2.20/32]
  hostCIDRs: [198.51.100.0/24]
```

- **They are off by default**, since only you know the addresses. Without the right ones the
  operator can't work.
- **Your network plugin must enforce them.** Calico and Cilium do. Flannel doesn't: there the
  policies exist, but have no effect, and nothing warns you.
- **Use the control plane nodes' own addresses**, not the one of the `kubernetes` Service.
  `kubectl get endpointslices kubernetes` shows them.
- **DNS is allowed to any address**, since clusters answer it in different places. With
  notifications or `kubernetesVersions.check` on, so is HTTPS, because these services have no
  fixed addresses.
- **Incoming:** only health checks and metrics, from anywhere in the cluster. Nothing can connect
  to the Jobs.

## The Proxmox token

- **Least privilege.** [The installation](getting-started/installation.md#1-create-the-proxmox-token) gives the
  token VM rights inside one resource pool only, clone rights on the templates, space on
  one disk storage, a dedicated ISO storage and one bridge or VLAN.
- **Kept out of Helm.** The chart only references a Secret you create
  (`proxmox.existingSecret`), so the token never appears in values, release history or
  rendered manifests. Use your secret manager (Sealed Secrets, External Secrets, SOPS).
- **Verified TLS.** The operator checks Proxmox's certificate. For a self-signed
  certificate, give it the CA (`proxmox.caConfigMap`) rather than turning verification
  off.
- **Guest agent.** Reading addresses needs `VM.GuestAgent.Audit` on Proxmox VE 9
  (informational commands only), and reading SSH host keys `VM.GuestAgent.FileRead` (any file in
  the guest). Where the guest's agent may not read files, the keys come with the informational
  commands. On 8, both need `VM.Monitor`, which also allows the agent's `exec` and file
  commands. All are granted on the operator's pool only, whose VMs the token can already rebuild
  with any cloud-init, so none adds reach.
- **Templates from cloud images** are off by default (`buildTemplates`). With them, whoever may
  create a VMTemplate makes a Proxmox node open an `https` URL, also one inside your network, and
  decides what new VMs start from. Give that right to as few people as the one to create
  HostConfigs. The checksum is required, so the server can't swap the image.
- **Ownership.** The operator only changes and deletes VMs whose description names its
  cluster and one of its node pools, inside its resource pool.

### Permissions of the Proxmox token

| Path | Role | Privileges | Why |
|---|---|---|---|
| `/pool/<pool>` | ProxmoxOperatorVM | `VM.Allocate` | create VMs in the pool, delete them |
| | | `VM.Audit` | read VM configuration and status |
| | | `VM.Config.*` | set CPU, memory, disks, network, CD-ROM, cloud-init and options (name, tags, start at boot) on its VMs |
| | | `VM.PowerMgmt` | start and shut down its VMs |
| | | `Pool.Audit` | list the pool's members |
| | | `VM.Monitor` (PVE 8) or `VM.GuestAgent.Audit` (PVE 9) | read each VM's addresses from its QEMU guest agent. Without it, VMs never become Ready |
| | | `VM.Monitor` (PVE 8) or `VM.GuestAgent.FileRead` (PVE 9) | read each VM's public SSH host keys, so that HostConfigs accept no other machine. Without it, they accept any key |
| `/vms/<template>` | ProxmoxOperatorTemplate | `VM.Clone`, `VM.Audit` | clone the template and read its configuration |
| `/storage/<disk storage>` | ProxmoxOperatorDisk | `Datastore.AllocateSpace`, `Datastore.Audit` | write the clones' disks, check the storage |
| `/storage/<ISO storage>` | ProxmoxOperatorISO | `Datastore.AllocateTemplate` | upload cloud-init ISOs |
| | | `Datastore.Allocate` | delete them again. It allows deleting *anything* on that storage, so use one only for this |
| | | `Datastore.Audit` | check the storage |
| `/sdn/zones/localnetwork/<bridge>[/<vlan>]` | ProxmoxOperatorNetwork | `SDN.Use` | attach VMs to the bridge (and VLAN) |
| `/mapping/pci/<mapping>` | PVEMappingUser, which Proxmox has | `Mapping.Use`, `Mapping.Audit` | only with `vm.pciDevices`: see the Proxmox nodes with these devices and pass them to VMs. A VM has full control of its device, and may change its firmware |
| `/nodes` | ProxmoxOperatorNodeAudit | `Sys.Audit` | read nodes' free memory to place VMs (read-only) |
| `/nodes` | ProxmoxOperatorDownload | `Sys.AccessNetwork` | only with `buildTemplates`: let a node download an image |
| `/storage/<image storage>` | ProxmoxOperatorImages | `Datastore.AllocateTemplate`, `Datastore.Audit` | only with `buildTemplates`: download images to it. It can't delete anything there |
| `/pool/<pool>` | ProxmoxOperatorTemplate | `VM.Clone`, `VM.Audit` | only with `buildTemplates`: clone the templates it built, which are in its pool |

Proxmox also checks `SDN.Use` for the template's own network when it's cloned. If the template's `net0` uses
another VLAN than the VMs, grant the role on that VLAN too, or on the whole bridge.

`--privsep 0` gives the token the rights of its user, which has no password and can't log in. The token can't see
or touch VMs outside the pool, except to clone the templates.

## The web page

The [web page](guides/web-page.md) is off by default. Without sign-in it only listens on `127.0.0.1` in its pod: only
someone who may use `port-forward` in the operator's namespace can open it. It refuses requests under any name but
`localhost`.

With sign-in it is reached over the network, and shows nothing about the cluster without a session. Sessions come
from an OpenID Connect provider, with PKCE, for members of the groups you list; an empty list is refused. They last
8 hours and are kept in the pod's memory. The chart's optional Dex runs with the same limits as the operator's pod, gets no
rights in Kubernetes, and is only reached through the page, which limits how fast passwords can be guessed. The
chart creates no Ingress without sign-in. The connection between the
ingress controller and the pod isn't encrypted by the page.

Its pod gets a Proxmox token of its own; the chart refuses the operator's Secret. In Kubernetes it may only list
VMNodePools, HostConfigs, nodes, and the events in the namespace `default`; with `ui.operatorResources: false` it gets
no Kubernetes token at all. It passes on names, states, addresses, conditions and events, but no `spec`. Its code only reads from Proxmox, but what the token may do is up to you: give it a role that
only reads. The page loads nothing from other servers.

With `ui.actions.groups`, people in these groups can have VMs of VMNodePools replaced and HostConfigs run again. The pod
may then patch VMNodePools and HostConfigs, and create events in the namespace `default`. Since whoever may change a
HostConfig is root on its hosts, the chart also creates a ValidatingAdmissionPolicy: whatever happens to the pod, the
API server only lets it set the annotations `pvekit.dev/replace` and `pvekit.dev/rerun`. Someone who takes over the
pod can still replace your VMs one after another and run your playbooks again. Requests from other websites are refused,
and each action is logged with the name and the provider's ID of who asked.

With `ui.actions.existingSecret`, they can also start and stop guests, with a Proxmox token of its own that needs nothing
but `VM.PowerMgmt`. The page doesn't limit which guests: give the token only those that these people may turn off. The
chart refuses the operator's Secret here as well.

## Cloud-init data

`userData` is stored in the CloudInitConfig and in each VM's ISO on Proxmox, both
readable by their administrators: don't put secrets in it.

## Notifications

With `notifications.enabled`, the operator sends the names and addresses of
VMs and Proxmox's error messages to the services of your webhooks, over HTTPS. Only the type `json` also takes an `http://` address. That is off by default. Each webhook's
URL comes from a Secret and is never logged.

With `kubernetesVersions.check`, the operator downloads the list of Kubernetes packages from
`pkgs.k8s.io` over HTTPS. That is off by default too. The request says nothing about your cluster
but its minor version. The address is fixed, so nobody who may only write HostConfigs can make the
operator ask another server. It only takes version numbers from the list; the packages themselves
are checked by the package manager of the node that installs them.

## Checking that a release is genuine

The image and the chart of each release are signed by the workflow that builds them. The
signature proves that they come from this repository's `main` branch, and that nobody changed
them since. There is no key that could be stolen: GitHub vouches for the workflow, through
[Sigstore](https://www.sigstore.dev/). Older releases have no signature.

With [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) 3 or later:

```bash
for ref in ghcr.io/ken501/proxmox-operator:vX.Y.Z ghcr.io/ken501/charts/proxmox-operator:X.Y.Z; do
  cosign verify "$ref" --output text \
    --certificate-identity https://github.com/Ken501/proxmox-operator/.github/workflows/publish.yml@refs/heads/main \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
done
```

It fails when there is no such signature. The image also has a list of what is inside (SBOM)
and of how it was built (provenance):

```bash
docker buildx imagetools inspect ghcr.io/ken501/proxmox-operator:vX.Y.Z --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/ken501/proxmox-operator:vX.Y.Z --format '{{ json .Provenance }}'
```

### Only allow genuine images in the cluster

A policy engine can check the signature whenever a pod is created. With
[Kyverno](https://kyverno.io/), tested with version 1.18:

```yaml
apiVersion: policies.kyverno.io/v1
kind: ImageValidatingPolicy
metadata:
  name: proxmox-operator-signature
spec:
  validationActions: [Deny]
  webhookConfiguration:
    timeoutSeconds: 30
  matchConstraints:
    resourceRules:
      - apiGroups: [""]
        apiVersions: ["v1"]
        operations: ["CREATE", "UPDATE"]
        resources: ["pods"]
  matchImageReferences:
    - glob: ghcr.io/ken501/proxmox-operator*
  attestors:
    - name: github
      cosign:
        keyless:
          identities:
            - issuer: https://token.actions.githubusercontent.com
              subject: https://github.com/Ken501/proxmox-operator/.github/workflows/publish.yml@refs/heads/main
        ctlog:
          url: https://rekor.sigstore.dev
  validations:
    - expression: images.containers.map(image, verifyImageSignatures(image, [attestors.github])).all(count, count > 0)
      message: The image isn't signed by proxmox-operator's release workflow.
```

It refuses v0.9.15 and older, which have no signature. To see its results before it refuses
anything, set `validationActions` to `[Audit]`. If you copy the image to a registry of your own,
change `glob`, and copy the signature with it: `oras cp -r` does that, `cosign copy` doesn't.

## Reporting a vulnerability

Please report vulnerabilities privately through
[GitHub security advisories](https://github.com/Ken501/proxmox-operator/security/advisories/new),
not in a public issue.
