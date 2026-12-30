# Roadmap

What exists is in the [project status](docs/README.md#project-status). This is what's
planned, roughly in order. It isn't a promise, and there are no dates. The
[milestones](https://github.com/Ken501/proxmox-operator/milestones) have every step.

## Next

- **Stability and security**, always first.
- **More Linux distributions** for nodes: Fedora and openSUSE Leap.
- **Proxmox VE 9:** testing on it. So far, everything was tested on 8.4.

## Later

- Notifications made for other services than Discord, such as Slack.
- A web UI that shows the Proxmox cluster and its nodes.
- LXC containers next to VMs.
- Newer minor versions of Kubernetes, and help with upgrading a cluster to them.
- Joining k3s clusters, then RKE2 clusters.
- Joining Kubernetes through cloud-init, without SSH.
- A stable API (`v1beta1`, then `v1`).

## Under consideration

- **Talos Linux nodes.** It has no SSH and gets its secrets in another way, so this needs research first. The
  [comparison](https://github.com/Ken501/proxmox-operator/issues/140) has the reasons for this and the other platforms. If you
  need one that isn't here, such as k0s, say so in its [issue](https://github.com/Ken501/proxmox-operator/issues/108).

## Not planned

- Creating control planes or whole clusters.
- Hypervisors other than Proxmox VE.

Something missing? Open an [issue](https://github.com/Ken501/proxmox-operator/issues).
