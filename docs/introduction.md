# Introduction

This page explains what proxmox-operator is and the ideas behind it. It assumes you have
used a computer's command line, and nothing else. Words in *italics* are in the
[glossary](glossary.md).

## The problem

[Proxmox VE](https://www.proxmox.com/en/proxmox-virtual-environment) turns physical
servers into hosts for *virtual machines* (VMs): software computers with their own
operating system. [Kubernetes](https://kubernetes.io) runs applications in containers
across a group of machines called *nodes*.

People often run Kubernetes on VMs in Proxmox. Adding a node then takes a series of
manual steps:

1. clone a VM template in Proxmox;
2. set its CPU, memory, disk and network;
3. start it, find its address and log in;
4. install a container runtime and the Kubernetes tools;
5. create a join token and run `kubeadm join`.

Doing it by hand is slow, and each machine ends up slightly different.

## The idea

proxmox-operator does these steps for you. You write down the result you want, in files
like this:

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: VMNodePool
metadata:
  name: workers
spec:
  cloudInitConfigRef:
    name: ubuntu
  replicas: 3
  vm:
    cores: 4
    memory: 8Gi
```

"I want three VMs with 4 cores and 8 GiB of memory, built the way `ubuntu` describes."
The operator creates them. If you change `3` to `5`, it adds two. If someone deletes one
in Proxmox, it creates a replacement.

This style is called *declarative*: you describe the goal, not the steps.

## What is an operator?

Kubernetes stores objects, such as "run three copies of this application", and has
programs called *controllers* that compare each object with reality and fix the
difference, again and again. That loop is called *reconciliation*.

```mermaid
flowchart LR
  A[You change an object] --> B[Controller compares it<br/>with reality]
  B -->|different| C[Take one step closer]
  C --> B
  B -->|same| D[Wait for the next change<br/>or check]
  D --> B
```

Kubernetes lets you add new kinds of objects, called *custom resources*. An *operator* is
a program that adds custom resources and the controllers for them. This one adds three:

| Custom resource | In one sentence | Everyday comparison |
|---|---|---|
| [CloudInitConfig](concepts/cloudinitconfig.md) | how a VM is built | the recipe |
| [VMNodePool](concepts/vmnodepool.md) | how many VMs, how big, and where | the order: "three of these" |
| [HostConfig](concepts/hostconfig.md) | what is set up on a machine after it starts | the instructions for the kitchen it arrives in |

## What you can do with it

- Keep a group of identical VMs running, for any purpose.
- Configure VMs or physical machines over SSH with Ansible playbooks.
- Turn those machines into nodes of your Kubernetes cluster.
- Let a pool [follow the load](concepts/vmnodepool.md#scaling-for-pending-pods): VMs are added for pods
  that don't fit, and removed when they are empty. This is off until you turn it on.
- Keep all of it in Git and apply it with a tool such as Argo CD or Flux.

## What it doesn't do

- It joins machines only to clusters made with **kubeadm**. Other bootstrap methods, such as
  kOps, are [under consideration](../ROADMAP.md#under-consideration).
- It doesn't install Proxmox VE, or create your first Kubernetes cluster. It needs both.
- It doesn't create or manage etcd and control plane nodes, only workers. You keep managing
  those, and the operator runs on them: see
  [Plan your cluster](getting-started/plan-your-cluster.md).
- It doesn't replace backups: deleting a VMNodePool deletes its VMs and their disks.

The API is `v1alpha1`, which means fields may still change between releases. Try it on a
test cluster first.

## Compared with other tools

| Tool | Difference |
|---|---|
| Terraform or OpenTofu | They act when you run them. The operator runs all the time and repairs what changed. |
| Ansible alone | You run it and keep the list of machines. A HostConfig runs Ansible for you, on new machines too. |
| [Cluster API](https://cluster-api.sigs.k8s.io) | Manages whole clusters from a management cluster. This operator adds VMs and workers to the cluster it runs in. |

## Where to go next

1. [Tutorial](getting-started/tutorial.md): from nothing to VMs that are Kubernetes nodes.
2. [Let nodes follow the load](guides/scale-with-the-load.md): add and remove them automatically.
3. [How it works](concepts/overview.md): the same ideas in more depth.
4. [FAQ](faq.md).
