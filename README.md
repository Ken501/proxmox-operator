# proxmox-operator

**Kubernetes nodes on your own Proxmox servers, there when you need them and gone when you don't.**

proxmox-operator is a Kubernetes operator that creates and manages
[Proxmox VE](https://www.proxmox.com/en/proxmox-virtual-environment) virtual machines from custom
resources, inspired by [Karpenter](https://karpenter.sh). You describe the machines you want in a few
lines of YAML. The operator clones them, sets them up, joins them to your cluster, repairs what
goes missing, and removes them when nothing runs on them any more.

## Why use it?

Adding a Kubernetes node on Proxmox by hand means cloning a template, setting its size, booting it,
finding its address, logging in, installing packages and running `kubeadm join`. Then you do it again for
the next one. And most of the time, those nodes sit there and use memory that something else could need.

With the operator:

- **Nodes follow the load.** Pods that don't fit get a new VM. When its work is done, the VM goes. A pool can
  go down to zero, so idle nodes don't hold your RAM and CPU.
- **You stay in control.** Limits cap how far a pool grows. Budgets and schedules say how many nodes may
  go at once, and when. Weights and strategies say which Proxmox servers get the VMs.
- **Every machine is built the same way**, from files you can keep in Git and apply with Argo CD or Flux.
- **It keeps going.** If a VM disappears, a new one takes its place. Two copies of the operator run by
  default, and the second takes over when the first one stops.
- **It asks for little.** The Proxmox token only needs rights on one resource pool, your template, and the storage
  and network you choose, plus read access to see how full your servers are. The operator itself runs without root.

It fits a homelab that is short on memory as well as a company's own servers. You can also use it
just for plain VMs, without joining them to a cluster.

## How it works

There are three building blocks, and you can start with the first two:

| You write a | It answers | Think of it as |
|---|---|---|
| [**CloudInitConfig**](docs/concepts/cloudinitconfig.md) | How is a VM built? Template, storage, network and first-boot settings | the recipe |
| [**VMNodePool**](docs/concepts/vmnodepool.md) | How many VMs, how big, and where? | the order |
| [**HostConfig**](docs/concepts/hostconfig.md) | What is set up on the machine once it runs? Ansible playbooks, and joining the cluster | the finishing touches |

```mermaid
flowchart LR
  P[Pods wait<br/>for a node] --> N[VMNodePool<br/>adds a VM]
  C[CloudInitConfig<br/>says how to build it] --> N
  N --> V[VM starts<br/>on Proxmox]
  V --> H[HostConfig<br/>joins it to the cluster]
  H --> R[Pods run]
  R -->|nothing left to do| D[VM is removed]
```

Two VMs with 2 cores and 4 GiB of memory look like this:

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: CloudInitConfig
metadata:
  name: ubuntu
spec:
  template:
    name: ubuntu-24.04
  storage: local-lvm
  isoStorage: operator-cloudinit
  network:
    bridge: vmbr0
---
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
    cpuType: x86-64-v2-AES
    memory: 4Gi
    diskSize: 32Gi
```

Change `replicas` to `3`, and a third one appears. To let a pool follow the load instead, start at zero,
set a limit, and add a HostConfig that joins the VMs:

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: VMNodePool
metadata:
  name: workers
spec:
  cloudInitConfigRef:
    name: ubuntu
  replicas: 0            # the smallest number of VMs
  limits:
    maxVMs: 5            # the largest
  scaling:
    pendingPods: true    # add VMs for pods that don't fit anywhere
  vm:
    cores: 4
    memory: 8Gi
    diskSize: 32Gi
---
apiVersion: pvekit.dev/v1alpha1
kind: HostConfig
metadata:
  name: workers
spec:
  vmNodePoolRef:
    name: workers
  ssh:
    user: ops
    privateKeySecretRef:
      name: workers-ssh
  kubeadmJoin: {}
```

Scaling is off until you allow it with the Helm value `scaleForPendingPods: true`, because the operator then
reads the pods of all namespaces. [Scaling for pending pods](docs/concepts/vmnodepool.md#scaling-for-pending-pods)
explains the details, and [Join machines to the cluster](docs/guides/join-hosts.md) what the VMs need.

## Status

Early development: the API is `v1alpha1`, so fields may still change between releases. Try it on a test cluster
first. Everything above works today, and the [project status](docs/README.md#project-status) tracks each feature.

## Supported clusters

**Tested with Kubernetes 1.36.** Older versions aren't tested, so parts of the operator may not
work there, even if it installs. Newer versions are added here once they are tested.

**Tested on x86-64 (Intel or AMD) with Proxmox VE 8.4.** Proxmox VE 9.3 is [only partly tested](docs/getting-started/installation.md#proxmox-ve-and-hardware)
so far, and arm64 servers aren't at all:
[scaling with the load](docs/guides/scale-with-the-load.md) doesn't work on arm64 yet. If you have
such servers, your [report](https://github.com/Ken501/proxmox-operator/issues/246) helps.

**Joining machines to a cluster works with clusters made with
[kubeadm](https://kubernetes.io/docs/reference/setup-tools/kubeadm/),
[k3s](docs/concepts/hostconfig.md#k3sjoin) or [RKE2](docs/concepts/hostconfig.md#rke2join).** Creating VMs and
configuring machines with Ansible works with any cluster.

## Getting started

You need a running Proxmox VE with a cloud-init template, which the operator can also
[build](docs/concepts/vmtemplate.md), and a running Kubernetes cluster with at least one
control plane node, better two. You manage those and etcd yourself, and this documentation assumes you know both
systems. The [prerequisites](docs/getting-started/installation.md#prerequisites) have the full list.

1. [Create the Proxmox token](docs/getting-started/installation.md#1-create-the-proxmox-token): one block of
   commands, with only the rights the operator needs.
2. [Install the operator](docs/getting-started/installation.md):

   ```bash
   kubectl create namespace proxmox-operator
   kubectl label namespace proxmox-operator pod-security.kubernetes.io/enforce=restricted
   kubectl -n proxmox-operator create secret generic proxmox-credentials \
     --from-literal=tokenID='proxmox-operator@pve!operator' \
     --from-literal=tokenSecret='<secret>'
   helm install proxmox-operator oci://ghcr.io/ken501/charts/proxmox-operator \
     --namespace proxmox-operator \
     --set proxmox.url=https://pve.example.com:8006 \
     --set proxmox.existingSecret=proxmox-credentials
   ```

3. [Quickstart](docs/getting-started/quickstart.md): your first CloudInitConfig and
   VMNodePool.
4. [Join machines to the cluster](docs/guides/join-hosts.md) with a HostConfig.
5. [Let nodes follow the load](docs/guides/scale-with-the-load.md), from zero and back.

For the whole way in one go, follow the [Tutorial](docs/getting-started/tutorial.md).

The [documentation](https://ken501.github.io/proxmox-operator/) ([as files](docs/README.md)) covers
the concepts, every field of the resources, configuration and [security](docs/security.md): the
operator's pod meets the **restricted** Pod Security Standard, runs as any non-root UID/GID, and its
Proxmox token is scoped to one resource pool.

## Contributing

Do you miss a feature, or did you find a bug?
[Open an issue](https://github.com/Ken501/proxmox-operator/issues/new/choose): you don't need to build
anything. Pull requests are welcome too: see [CONTRIBUTING.md](CONTRIBUTING.md) and the
[roadmap](ROADMAP.md). Report vulnerabilities [privately](SECURITY.md).
[docs/development.md](docs/development.md) explains
how to build, test and change the API.

## Versioning

Releases follow [semantic versioning](https://semver.org) and are made by the
[Release](.github/workflows/release.yml) workflow on every push to `main`. The merged pull
request's label picks the bump:

| Label | Bump | When |
|---|---|---|
| `release:major` | `v1.4.2` → `v2.0.0` | Breaking change: something removed, renamed or behaving differently |
| `release:minor` | `v1.4.2` → `v1.5.0` | New feature |
| `release:patch` | `v1.4.2` → `v1.4.3` | Bug fix or CVE patch. Also used when no label is set |
| `release:skip` | none | Docs or CI only |

The workflow creates the tag `vX.Y.Z` on the merge commit, bumping the highest existing
`vX.Y.Z` tag (the first release is `v1.0.0` when there's none), moves the major tag `vX`
to it, and publishes a GitHub Release with generated notes. Releases run one at a time in
merge order, and re-running one for an already-tagged commit does nothing. Never create,
move or delete these tags by hand.

Releases continue from the seed tag `v0.0.0` on the initial commit: the project stays
on `v0.x` while the API is alpha, and a `release:major` pull request will make `v1.0.0`.

Each release publishes the image `ghcr.io/ken501/proxmox-operator:vX.Y.Z` and the Helm
chart `oci://ghcr.io/ken501/charts/proxmox-operator` version `X.Y.Z`; every merge also
refreshes the `main` image. Each pull request build pushes the image
`pr-<number>` and a [test chart](docs/development.md#before-you-open-a-pull-request).

## License

[GPL-3.0](LICENSE)
