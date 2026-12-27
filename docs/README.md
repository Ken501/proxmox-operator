# proxmox-operator documentation

proxmox-operator is a Kubernetes operator that creates and manages Proxmox VE virtual
machines from custom resources. You describe *how* VMs are built once, describe pools of VMs,
and the operator keeps those pools at their size. It can also configure the VMs with Ansible
and join them to your cluster. On request, it adds
VMs when pods can't be scheduled, and removes them when they are no longer needed.

## Where to start

| You want to | Read |
|---|---|
| understand what this is, from zero | [Introduction](introduction.md) |
| know what you manage and what the operator manages | [Plan your cluster](getting-started/plan-your-cluster.md) |
| try it, step by step | [Tutorial](getting-started/tutorial.md) |
| have nodes come and go with the load | [Let nodes follow the load](guides/scale-with-the-load.md) |
| install it, knowing Kubernetes and Proxmox | [Install the operator](getting-started/installation.md) |
| look up a word | [Glossary](glossary.md) |
| fix something | [Troubleshooting](troubleshooting.md) |

## Contents

**Getting started**

- [Plan your cluster](getting-started/plan-your-cluster.md): who manages what, where the
  operator runs, addresses, and replacing workers you already have.

1. [Prepare Proxmox](getting-started/proxmox-setup.md): a least-privilege user, its API
   token and the storage the operator needs.
2. [Install the operator](getting-started/installation.md) with Helm.
3. [Quickstart](getting-started/quickstart.md): your first CloudInitConfig and VMNodePool.
4. [Tutorial](getting-started/tutorial.md): all of it in one go, up to working Kubernetes
   nodes.

**Concepts**

- [How it works](concepts/overview.md): the resources, and the reconcile loop.
- [CloudInitConfig](concepts/cloudinitconfig.md): how VMs are built (template, storage,
  network, cloud-init, joining Kubernetes).
- [VMNodePool](concepts/vmnodepool.md): pools of VMs (size, placement, replicas, limits,
  scaling).
- [HostConfig](concepts/hostconfig.md): configures VMs and other machines over SSH with
  Ansible, and joins them to the cluster.

**Guides**

- [Join machines to the cluster](guides/join-hosts.md) with a HostConfig, step by step.
- [Let nodes follow the load](guides/scale-with-the-load.md): VMs come when pods need them, and go again.

**Reference**

- [API reference](reference/api.md): every field of every resource, generated from the
  Go types.
- [Configuration](reference/configuration.md): Helm values, flags and environment
  variables.

**Operating**

- [Operations](operations.md): health, logs, metrics, notifications, high
  availability, backup, upgrades, rotating credentials and pausing.
- [Troubleshooting](troubleshooting.md): symptoms and fixes.
- [FAQ](faq.md)
- [Security](security.md): who can do what, the pod's security defaults, running as another UID/GID,
  Pod Security enforcement, and how the Proxmox token is protected.

**Contributing**

- [Contributing](../CONTRIBUTING.md): how to report, suggest and change things.
- [Rules for this repository](../AGENTS.md), for people and AI agents: where to start and what to keep to.
- [Development](development.md): building, testing, generating code and docs, releases.
- [Roadmap](../ROADMAP.md) and [governance](../GOVERNANCE.md)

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
| HostConfig: copies files, such as certificates, from Secrets and ConfigMaps | Done |
| HostConfig: joins hosts and a VMNodePool's VMs to the cluster with kubeadm | Done |
| Joining clusters made with other tools, such as kOps | Under consideration |
| Joining VMs through cloud-init (`CloudInitConfig.spec.kubernetes`) | Planned |
| Draining and deleting the Node when its VM is deleted | Done |
| Adding VMs for pending pods (off by default) | Done |
| Removing empty VMs, in pools that add them for pending pods | Done |
| Removing underused VMs, by moving their pods to other nodes | Done |
| Budgets: how many VMs may go at once, and when | Done |
| Choosing Proxmox nodes: a list, weights, strategies, and limits for memory and VMs per node | Done |
| Protecting nodes and pods with an annotation, and a dry run for underused nodes | Done |
| Labels, annotations and a role on the VMs' Kubernetes nodes | Done |
| Pausing a resource with an annotation | Done |
| Metrics, alerts and a Grafana dashboard | Done |
| Notifications through a webhook, in Discord | Done |
| Signed images and charts, with an SBOM and provenance for the image | Done |
| High availability: two replicas by default, one active | Done |

The concept pages describe the full design and say where a behaviour is still planned.
