# Roadmap

What exists is in the [project status](docs/README.md#project-status). This is what's
planned, roughly in order. It isn't a promise, and there are no dates.

## Next

- **Scaling for pending pods.** Add VMs when pods can't be scheduled, and remove empty
  ones, within a VMNodePool's `limits`.

## Later

- Notifications in other services than Discord, such as Slack, and a generic JSON webhook.
- Joining Kubernetes through cloud-init, without SSH.
- The label `pvekit.dev/proxmox-node` on nodes.
- Signed images with an SBOM and provenance.
- A stable API (`v1beta1`, then `v1`).

## Under consideration

- **Bootstrap methods other than kubeadm**, such as kOps. Today HostConfigs can only join
  machines to clusters made with kubeadm. Nothing is decided yet: if you need another one,
  say which in an [issue](https://github.com/Ken501/proxmox-operator/issues).

## Not planned

- Creating control planes or whole clusters.
- Hypervisors other than Proxmox VE.

Something missing? Open an [issue](https://github.com/Ken501/proxmox-operator/issues).
