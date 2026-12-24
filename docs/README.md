# proxmox-operator documentation

proxmox-operator is a Kubernetes operator that creates and manages Proxmox VE virtual
machines from custom resources. It's inspired by [Karpenter](https://karpenter.sh): you
describe *how* VMs are built once, describe pools of VMs, and the operator keeps those
pools at the right size, including adding nodes to your cluster when pods can't be
scheduled.

## Contents

**Getting started**

1. [Prepare Proxmox](getting-started/proxmox-setup.md): a least-privilege user, its API
   token and the storage the operator needs.
2. [Install the operator](getting-started/installation.md) with Helm.
3. [Quickstart](getting-started/quickstart.md): your first CloudInitConfig and VMNodePool.

**Concepts**

- [How it works](concepts/overview.md): the resources, the reconcile loop and how it
  maps to Karpenter.
- [CloudInitConfig](concepts/cloudinitconfig.md): how VMs are built (template, storage,
  network, cloud-init, joining Kubernetes).
- [VMNodePool](concepts/vmnodepool.md): pools of VMs (size, placement, replicas, limits,
  scaling).
- [HostConfig](concepts/hostconfig.md): configures VMs and other machines over SSH with
  Ansible, and joins them to the cluster.

**Guides**

- [Join machines to the cluster](guides/join-hosts.md) with a HostConfig, step by step.

**Reference**

- [API reference](reference/api.md): every field of every resource, generated from the
  Go types.
- [Configuration](reference/configuration.md): Helm values, flags and environment
  variables.

**Operating**

- [Security](security.md): the pod's security defaults, running as another UID/GID,
  Pod Security enforcement, and how the Proxmox token is protected.

**Contributing**

- [Development](development.md): building, testing, generating code and docs, releases.

## Project status

The API is `v1alpha1`: fields may still change between minor releases.

| Feature | Status |
|---|---|
| CRDs with validation, defaults and printer columns | Done |
| CloudInitConfig: checks the template and storages against Proxmox | Done |
| VMNodePool: checks its CloudInitConfig, VM size and placement | Done |
| VMNodePool: creates, configures, starts and deletes VMs to keep `replicas` | Done |
| Cloud-init: merges `userData` with hostname, user and SSH keys, delivers it as a NoCloud ISO | Done |
| Deleting a VMNodePool deletes its VMs and ISOs (finalizer) | Done |
| VM addresses from the QEMU guest agent; a VM is Ready once the agent answers | Done |
| HostConfig: configures hosts over SSH with Ansible, in Jobs | Done |
| HostConfig: joins hosts and a VMNodePool's VMs to the cluster with kubeadm | Done |
| Joining VMs through cloud-init (`CloudInitConfig.spec.kubernetes`) | Planned |
| Draining and deleting the Node when its VM is deleted | Planned |
| Adding VMs for pending pods, removing empty ones | Planned |

The concept pages describe the full design and say where a behaviour is still planned.
