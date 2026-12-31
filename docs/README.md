# proxmox-operator documentation

proxmox-operator is a Kubernetes operator that creates and manages Proxmox VE virtual
machines from custom resources. You describe *how* VMs are built once, describe pools of VMs,
and the operator keeps those pools at their size. It can also configure the VMs with Ansible
and join them to your cluster. On request, it adds
VMs when pods can't be scheduled, and removes them when they are no longer needed.

## Where to start

| You want to | Read |
|---|---|
| understand what this is, and why you would use it | [Introduction](introduction.md) |
| know what you need first | [Prerequisites](getting-started/installation.md#prerequisites) |
| try it, step by step | [Tutorial](getting-started/tutorial.md) |
| have nodes come and go with the load | [Let nodes follow the load](guides/scale-with-the-load.md) |
| install it | [Install the operator](getting-started/installation.md) |
| look up a word | [Glossary](glossary.md) |
| fix something | [Troubleshooting](troubleshooting.md) |

## Contents

**Getting started**

1. [Install the operator](getting-started/installation.md): what you need first, the Proxmox token and the Helm chart.
2. [Quickstart](getting-started/quickstart.md): your first CloudInitConfig and VMNodePool.
3. [Tutorial](getting-started/tutorial.md): all of it in one go, up to working Kubernetes
   nodes.

**Concepts**

- [How it works](concepts/overview.md): the resources, and the reconcile loop.
- [VMTemplate](concepts/vmtemplate.md): VM templates that the operator builds from cloud images
- [CloudInitConfig](concepts/cloudinitconfig.md): how VMs are built (template, storage,
  network, cloud-init, joining Kubernetes).
- [VMNodePool](concepts/vmnodepool.md): pools of VMs (size, placement, replicas, limits,
  scaling).
- [HostConfig](concepts/hostconfig.md): configures VMs and other machines over SSH with
  Ansible, and joins them to the cluster.

**Guides**

- [Join machines to the cluster](guides/join-hosts.md) with a HostConfig, step by step.
- [Let nodes follow the load](guides/scale-with-the-load.md): VMs come when pods need them, and go again.
- [See the cluster on a web page](guides/web-page.md): a map of the nodes, VMs and storages.
- [Let people sign in to it](guides/sign-in.md): with accounts of your own, GitHub, LDAP and others.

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
| Static addresses from a range, instead of DHCP | Done |
| Several network interfaces per VM, and their MTU | Done |
| Linked clones, which take almost no time and less space | Done |
| Extra disks for VMs | Done |
| Firewall rules for VMs | Done |
| HostConfig: configures hosts over SSH with Ansible, in Jobs | Done |
| HostConfig: copies files, such as certificates, from Secrets and ConfigMaps | Done |
| HostConfig: joins hosts and a VMNodePool's VMs to the cluster with kubeadm | Done |
| HostConfig: chooses the versions of Kubernetes and containerd, and follows new patch versions | Done |
| HostConfig: package and image mirrors, and an HTTP proxy | Done |
| HostConfig: brings changes to a few hosts at a time (off by default) | Done |
| HostConfig: joins hosts and a VMNodePool's VMs to a k3s or RKE2 cluster | Done |
| Joining VMs through cloud-init (`CloudInitConfig.spec.kubernetes`) | Planned |
| Draining and deleting the Node when its VM is deleted | Done |
| Adding VMs for pending pods (off by default) | Done |
| Removing empty VMs, in pools that add them for pending pods | Done |
| Removing underused VMs, by moving their pods to other nodes | Done |
| Budgets: how many VMs may go at once, and when | Done |
| Choosing Proxmox nodes: a list, weights, strategies, and limits for memory and VMs per node | Done |
| VMTemplate: makes VM templates from cloud images (off by default) | Done |
| VMTemplate: installs packages in its templates | Done |
| Replacing outdated VMs step by step when their configuration changes (off by default) | Done |
| Restarting or replacing VMs that stay unhealthy, and those of a Proxmox node that fails (off by default) | Done |
| Emptying a Proxmox node for maintenance | Done |
| Protecting nodes and pods with an annotation, and a dry run for underused nodes | Done |
| Labels, annotations and a role on the VMs' Kubernetes nodes | Done |
| Pausing a resource with an annotation | Done |
| Metrics, alerts and a Grafana dashboard | Done |
| Notifications through a webhook, in Discord, Slack or as plain JSON | Done |
| Signed images and charts, with an SBOM and provenance for the image | Done |
| High availability: two replicas by default, one active | Done |

The concept pages describe the full design and say where a behaviour is still planned.
