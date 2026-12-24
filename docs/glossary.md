# Glossary

| Term | Meaning |
|---|---|
| **Ansible** | A tool that configures machines over SSH from files called playbooks. |
| **API token** | A credential for a program. The operator uses one to talk to Proxmox. |
| **Bootstrap token** | A short-lived password that lets a new machine join a Kubernetes cluster. |
| **CNI, network plugin** | The software that gives pods their network, such as Calico, Cilium or Flannel. |
| **Cloud image** | An operating system disk made for VMs, with cloud-init installed. |
| **Cloud-init** | A program in most cloud images that sets a VM up on its first boot: name, users, SSH keys, packages. |
| **Cluster** | A group of machines that work as one. Both Kubernetes and Proxmox have clusters; the docs say which. |
| **Condition** | An entry in a resource's status that says whether something is true, and why: `Ready=False, TemplateNotFound`. |
| **Container runtime** | The program that runs containers on a node, such as containerd. |
| **Control plane** | The part of Kubernetes that makes decisions: the API server, scheduler and controllers. |
| **Controller** | A program that keeps reality in line with one kind of object. |
| **Custom resource (CR)** | An object of a kind that was added to Kubernetes. |
| **CustomResourceDefinition (CRD)** | What adds such a kind: its name, fields and validation. |
| **Declarative** | Describing the result you want instead of the steps to it. |
| **Drain** | Move the pods off a node before maintenance or removal. |
| **Finalizer** | A mark that keeps an object from disappearing until a controller has cleaned up. |
| **Helm, chart** | Helm installs applications on Kubernetes from packages called charts. |
| **Idempotent** | Safe to run again: the second time changes nothing. |
| **Job** | A Kubernetes object that runs a container until it finishes. |
| **kubeadm** | The Kubernetes tool that creates clusters and joins machines to them. |
| **kubelet** | The Kubernetes agent on each node. |
| **Label** | A key and value on an object, used to select it. |
| **Namespace** | A folder for objects in Kubernetes. *Cluster-scoped* objects, like this operator's, aren't in one. |
| **Node** | In Kubernetes, a machine that runs pods. In Proxmox, a physical server. The docs say "Proxmox node" for the second. |
| **Operator** | A program that adds custom resources to Kubernetes and the controllers for them. |
| **Playbook** | A YAML file that tells Ansible what to do on which machines. |
| **Pod** | The smallest thing Kubernetes runs: one or more containers. |
| **QEMU guest agent** | A program inside a VM that answers questions from Proxmox, such as its IP address. |
| **Reconcile** | Compare an object with reality and fix the difference. |
| **Resource pool** | A Proxmox group of VMs that permissions can be given on. |
| **Secret** | A Kubernetes object for passwords and keys. |
| **Spec, status** | The two halves of a resource: what you want, and what the operator observed. |
| **Taint, toleration** | A taint keeps pods off a node, except those that tolerate it. |
| **Template** | A Proxmox VM that is only used to make copies. |
| **VMID** | The number that identifies a VM in Proxmox. |
