# Roadmap

What exists is in the [project status](docs/README.md#project-status). This is what's
planned, roughly in order. It isn't a promise, and there are no dates. The
[milestones](https://github.com/Ken501/proxmox-operator/milestones) have every step.

## Next

- **Stability and security**, always first.
- **More for nodes that follow the load:** names made from a VM's address and other details, another pool that
  takes over when Proxmox has no room, and more kinds of pods that get a VM.
- **VM templates from cloud images:** name an image, and the operator makes the template. Today you make it yourself.

## Later

- Notifications in other services than Discord, such as Slack, and a generic JSON webhook.
- A web UI that shows the Proxmox cluster and its nodes.
- LXC containers next to VMs.
- Choosing the Kubernetes version of new nodes, and replacing nodes step by step when something changes.
- Joining Kubernetes through cloud-init, without SSH.
- A stable API (`v1beta1`, then `v1`).

## Under consideration

- **Bootstrap methods other than kubeadm**, such as kOps. Today HostConfigs can only join
  machines to clusters made with kubeadm. Nothing is decided yet: if you need another one,
  say which in an [issue](https://github.com/Ken501/proxmox-operator/issues).

## Not planned

- Creating control planes or whole clusters.
- Hypervisors other than Proxmox VE.

Something missing? Open an [issue](https://github.com/Ken501/proxmox-operator/issues).
