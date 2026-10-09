# CloudInitConfig

A CloudInitConfig describes how VMs are built: the template they are cloned from,
where their disks and cloud-init data go, their network, what cloud-init does on first
boot, and whether they join Kubernetes. It holds no sizes or counts; those are in the
[VMNodePools](vmnodepool.md) that use it.

- **Scope:** cluster
- **Short name:** `cic` (`kubectl get cic`)
- **Field reference:** [API reference → CloudInitConfig](../reference/api.md#cloudinitconfig)

## Example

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
    vlan: 20
    model: virtio
  user: ops
  sshAuthorizedKeys:
    - ssh-ed25519 AAAA... ops@example.com
  userData: |
    #cloud-config
    timezone: UTC
    packages:
      - htop
  tags:
    - web
```

## Fields

### `template` (required)

The Proxmox VM template VMs are cloned from, by `name` or by `vmid` (exactly one).

Several templates may share a name, typically one per node when templates sit on
local storage. The operator then clones the template on the node it placed the VM on,
and otherwise any template with that name (which needs the template's disks on shared
storage). `status.templates` lists every match:

```yaml
status:
  templates:
    - node: pve1
      vmid: 9000
    - node: pve2
      vmid: 9001
```

The token only sees templates it has a grant on (see
[Prepare Proxmox](../getting-started/proxmox-setup.md)); an existing template without one
reports `TemplateNotFound`.

The template must have cloud-init and the QEMU guest agent installed.

### `storage` (required)

The storage the clones' disks are written to (a full clone). It must allow the
`images` content type and exist on every node VMs may be placed on.

### `isoStorage` (required)

The storage the operator uploads each VM's cloud-init ISO to. It must allow the `iso`
content type. A dedicated directory storage is best; see
[Prepare Proxmox](../getting-started/proxmox-setup.md#2-create-the-pool-the-roles-and-the-iso-storage)
for why.

### `network`

The VM's first network interface, `net0`. It gets its address from DHCP.

| Field | Default | Meaning |
|---|---|---|
| `bridge` | `vmbr0` | Proxmox bridge |
| `vlan` | none (untagged) | VLAN tag, 1–4094 |
| `model` | `virtio` | NIC model: `virtio`, `e1000`, `e1000e`, `rtl8139` or `vmxnet3` |

### `user` and `sshAuthorizedKeys`

`user` renames the image's default user (for example `ubuntu`); leave it out to keep
it. `sshAuthorizedKeys` are added to that user. Set the user here or in `userData`,
not in both.

### `userData`

A cloud-config document. It must start with `#cloud-config`, which the API server
checks, and be valid YAML, which the controller checks (`InvalidUserData`). The
operator merges its own settings into it (planned):

| Key | Set by the operator |
|---|---|
| `hostname`, `fqdn` | the VM's name |
| `user`, `ssh_authorized_keys` | from `user` and `sshAuthorizedKeys` |
| `runcmd` | the Kubernetes join steps, **appended** after your own commands |
| `write_files` | the kubeadm join configuration, appended |

Everything else is yours. Don't put secrets in `userData`: anyone who can read the
CloudInitConfig can read it.

### `kubernetes`

When set, every VM joins the cluster the operator runs in. See
[Joining Kubernetes](#joining-kubernetes).

| Field | Default | Meaning |
|---|---|---|
| `apiServerEndpoint` | from `kube-public/cluster-info` | `host:port` of the API server VMs join |
| `tokenTTL` | `1h` | lifetime of each VM's bootstrap token |

### `tags`

Proxmox tags added to every VM, next to the operator's own. Lower-case letters,
digits and `_ . + -`.

## Joining Kubernetes

> **Status:** planned. Today the field is validated and stored.

With `kubernetes` set, the operator turns each VM into a node with `kubeadm join`:

1. It creates a bootstrap token for the VM (a `bootstrap-token-*` Secret in
   `kube-system`, valid for `tokenTTL`).
2. It reads the cluster CA from the `kube-root-ca.crt` ConfigMap to pin it
   (`--discovery-token-ca-cert-hash`), and the API server address from `cluster-info`
   unless `apiServerEndpoint` is set.
3. It writes a kubeadm `JoinConfiguration` with the node name, labels and taints from
   the VMNodePool, and appends `kubeadm join --config ...` to `runcmd`.
4. Once the node registers, it deletes the token and marks the VM `Ready` when the node
   is.

The image or `userData` must provide a container runtime, `kubeadm` and `kubelet`
matching the cluster's version. A template with them pre-installed (a "golden image")
joins in about a minute; installing them from `userData` takes a few more.

VMNodePools built from a config with `kubernetes` also
[scale for pending pods](vmnodepool.md#scaling-for-pending-pods).

## Status

```yaml
status:
  observedGeneration: 1
  templates:
    - node: pve1
      vmid: 9000
  conditions:
    - type: Ready
      status: "True"
      reason: Ready
      message: template named "ubuntu-24.04" found on 1 node(s); storages are usable
```

### Conditions

| Type | Status | Reason | Meaning |
|---|---|---|---|
| `Ready` | True | `Ready` | template and storages exist and are usable |
| `Ready` | False | `TemplateNotFound` | no template matches, or the token has no grant on it |
| `Ready` | False | `StorageNotFound` | a storage doesn't exist, is disabled or the token has no grant on it |
| `Ready` | False | `StorageContentMissing` | `storage` doesn't allow `images`, or `isoStorage` doesn't allow `iso` |
| `Ready` | False | `InvalidUserData` | `userData` isn't valid YAML |
| `Ready` | Unknown | `ProxmoxError` | the API couldn't be reached; retried with backoff |

The controller checks each config again every `resyncPeriod`, so fixing something on
the Proxmox side (adding a grant, creating the template) clears the condition without
touching the resource.

## Validation

The API server rejects a CloudInitConfig when:

- `template` sets both or neither of `name` and `vmid`;
- `template.vmid` is below 100;
- `userData` doesn't start with `#cloud-config`;
- `network.vlan` is outside 1–4094, or `network.model` isn't a known model;
- a tag or `user` has characters Proxmox or Linux doesn't accept;
- `kubernetes.apiServerEndpoint` isn't `host:port`.

## Changing a CloudInitConfig

Changes apply to VMs created afterwards. Existing VMs keep what they were built with;
scale the VMNodePool down and up, or delete VMs, to roll them.
