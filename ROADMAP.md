# Roadmap

What exists is in the [project status](docs/README.md#project-status). This is what's
planned, roughly in order. It isn't a promise, and there are no dates.

## Next

- **Node cleanup.** Drain a VM's Kubernetes node before the VM is deleted, and delete the
  Node object afterwards.
- **Scaling for pending pods.** Add VMs when pods can't be scheduled, and remove empty
  ones, within a VMNodePool's `limits`.

## Later

- Joining Kubernetes through cloud-init, without SSH.
- The label `pvekit.dev/proxmox-node` on nodes.
- Metrics of the operator's own: VMs by phase, time until a VM is Ready, runs by result.
- Signed images with an SBOM and provenance.
- A stable API (`v1beta1`, then `v1`).

## Not planned

- Creating control planes or whole clusters.
- Hypervisors other than Proxmox VE.

Something missing? Open an [issue](https://github.com/Ken501/proxmox-operator/issues).
