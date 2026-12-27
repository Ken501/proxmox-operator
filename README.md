# proxmox-operator

A Kubernetes operator that creates and manages [Proxmox VE](https://www.proxmox.com/en/proxmox-virtual-environment)
virtual machines from custom resources, inspired by [Karpenter](https://karpenter.sh).

You describe once how VMs are built (a template, storage, network and cloud-init) in a
**CloudInitConfig**, and pools of VMs in **VMNodePools**. The operator keeps each pool at
its size. A **HostConfig** configures those VMs, or any other machine, over SSH with
Ansible, and joins them to your cluster with kubeadm. On request, it adds VMs when
pods can't be scheduled, and removes them when they are empty.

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
    memory: 4Gi
    diskSize: 32Gi
```

## Status

Early development; the API is `v1alpha1`. Today the operator keeps each VMNodePool at
its size: it clones, configures and starts VMs with their cloud-init, reports their
addresses from the QEMU guest agent, and deletes them when the pool shrinks or goes
away. HostConfigs run Ansible playbooks on machines and join them to the cluster.
Pools can follow the load, down to zero VMs. The
[project status](docs/README.md#project-status) tracks each feature.

## Supported clusters

**Tested with Kubernetes 1.36.** Older versions aren't tested, so parts of the operator may not
work there, even if it installs. Newer versions are added here once they are tested.

**Joining machines to a cluster currently works only with clusters made with
[kubeadm](https://kubernetes.io/docs/reference/setup-tools/kubeadm/).** Creating VMs and
configuring machines with Ansible works with any cluster. Whether to support other bootstrap
methods, such as kOps, is under consideration for the future; see the [roadmap](ROADMAP.md).

## Getting started

1. [Prepare Proxmox](docs/getting-started/proxmox-setup.md): a least-privilege user and
   API token.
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

New to operators or Proxmox? Start with the [Introduction](docs/introduction.md) and the
[Tutorial](docs/getting-started/tutorial.md).

The [documentation](docs/README.md) covers the concepts, every field of the resources,
configuration and [security](docs/security.md): the operator's pod meets the
**restricted** Pod Security Standard, runs as any non-root UID/GID, and its Proxmox
token is scoped to one resource pool.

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
