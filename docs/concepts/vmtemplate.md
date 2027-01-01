# VMTemplate

A VMTemplate lets the operator build a Proxmox VM template from a distribution's cloud image, and
replace it when you name a newer image. It is optional: templates that you make by hand or with
other tools work as well.

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: VMTemplate
metadata:
  name: ubuntu-24.04
spec:
  image:
    url: https://cloud-images.ubuntu.com/releases/noble/release-20261201/ubuntu-24.04-server-cloudimg-amd64.img
    checksum: sha256:<the 64 digits from the SHA256SUMS file next to the image>
  cpuType: x86-64-v2-AES
  storage: local-lvm
  imageStorage: shared-nfs
```

In Proxmox, the template gets the name of the VMTemplate. A [CloudInitConfig](cloudinitconfig.md)
selects it like any other:

```yaml
  template:
    name: ubuntu-24.04
```

You can create both at once: the CloudInitConfig becomes Ready as soon as the template is.

## Turn it on

It is off by default, since the Proxmox token needs more rights for it. Run this as `root` on a
Proxmox node, with the values from [the installation](../getting-started/installation.md#1-create-the-proxmox-token):

```bash
POOL=proxmox-operator
USER=proxmox-operator@pve
IMAGE_STORAGE=shared-nfs       # a file storage that you have, such as NFS or a directory

pvesm set "$IMAGE_STORAGE" --content images,iso,import   # what it allows now, and import
pveum role add ProxmoxOperatorDownload --privs "Sys.AccessNetwork"
pveum role add ProxmoxOperatorImages --privs "Datastore.AllocateTemplate Datastore.Audit"

pveum acl modify /nodes --users "$USER" --roles ProxmoxOperatorDownload
pveum acl modify "/pool/$POOL" --users "$USER" --roles ProxmoxOperatorTemplate
pveum acl modify "/storage/$IMAGE_STORAGE" --users "$USER" --roles ProxmoxOperatorImages
```

`--content` replaces the list, so name everything that the storage allows now
(`grep -A9 shared-nfs /etc/pve/storage.cfg`).

**The downloads stay** on the storage with these rights, usually less than 1 GB each. Proxmox has no
right to delete only images: `Datastore.Allocate` also covers the disks of all VMs on the storage, so
don't grant it on one that has any. On a storage that is only for the operator you can grant it, with
the role `ProxmoxOperatorISO`. Then the operator deletes each image after the last build from it.

With a shared storage such as NFS, an image is downloaded once for all nodes.

Then set the Helm value `buildTemplates` to `true`. If you installed the operator before it had
VMTemplates, apply the chart's CRDs first: `helm upgrade` doesn't add them.

## Fields

| Field | Meaning |
|---|---|
| `image.url` | where a Proxmox node downloads the image; `https` only |
| `image.checksum` | `sha256:` or `sha512:` and the digits. Required: an image that doesn't match is never used |
| `image.format` | `qcow2` (default), `raw` or `vmdk`. Most cloud images are qcow2, also when they are called `.img` |
| `storage` | storage for the template's disk. It can't be changed: create another VMTemplate |
| `imageStorage` | storage for the download, with the content type `import` |
| `cpuType` | the CPU type of VMs from this template, unless their VMNodePool sets another. Set it here or there, see [CPU type](vmnodepool.md#cpu-type). It counts for templates built from now on |
| `prepare` | what cloud-init does in the VM before it becomes a template, see [below](#install-packages-first) |
| `nodes` | the Proxmox nodes that get a template. By default one node if `storage` is shared, and otherwise every node that has it |

Use a URL that names a release. Behind a URL such as `.../current/...` the image changes, and then
the checksum doesn't match any more.

## What happens

For one node after the other, the operator

1. lets the node download the image, and Proxmox check it;
2. makes a VM of it in its resource pool, with a serial console and the guest agent turned on;
3. with `prepare`, starts the VM and waits until cloud-init is done, as [below](#install-packages-first);
4. turns the VM into a template, and deletes the download if it may.

`Ready` is true once every node has its template. A build that fails is tried again after 15
minutes, or at once when you change the VMTemplate. If it failed only because another task held a lock in
Proxmox for too long, the next try is after about a minute. If the operator restarts, it goes on where it was.

Without `prepare`, the image is used as it is. Cloud images usually don't have the QEMU guest agent, so leave
[`installGuestAgent`](cloudinitconfig.md#installguestagent) on.

## Install packages first

A VM that becomes a Kubernetes node installs the guest agent, containerd, kubeadm and kubelet on its first
boot, which takes a good part of the time until the node is there and needs the package servers each time.
With `prepare`, that happens once, in the template:

```yaml
spec:
  prepare:
    isoStorage: local          # allows ISO images
    network:
      bridge: vmbr0            # with DHCP, and a way to the package servers
    diskSize: 8Gi              # these packages nearly fill Ubuntu's image
    userData: |
      #cloud-config
      packages: [ca-certificates, curl, containerd]
      runcmd:
        - curl -fsSL -o /etc/apt/keyrings/kubernetes-apt-keyring.asc https://pkgs.k8s.io/core:/stable:/v1.36/deb/Release.key
        - echo "deb [signed-by=/etc/apt/keyrings/kubernetes-apt-keyring.asc] https://pkgs.k8s.io/core:/stable:/v1.36/deb/ /" > /etc/apt/sources.list.d/kubernetes.list
        - apt-get update
        - apt-get install -y kubeadm kubelet
        - apt-mark hold kubeadm kubelet
```

| Field | Default | Meaning |
|---|---|---|
| `userData` | required | a cloud-config, as in a [CloudInitConfig](cloudinitconfig.md#userdata). The operator adds the guest agent |
| `isoStorage` | required | storage for the ISO with it, which is deleted afterwards |
| `network` | `vmbr0` | bridge, VLAN and model of the VM's network card, as in a [CloudInitConfig](cloudinitconfig.md#network) |
| `cores`, `memory` | `2`, `2Gi` | what the VM has meanwhile |
| `diskSize` | the image's | grows the disk first. VMs can't have a smaller one than their template |
| `timeout` | `30m` | how long it may take |

- **HostConfigs stay the same.** With [`versions`](hostconfig.md#versions), they install those if the template has
  others, so an older template still works and only takes longer. Without, a node keeps the versions in the
  template, also when there is a newer patch version.
- **The guest agent is in the template too.** Set
  [`installGuestAgent: false`](cloudinitconfig.md#installguestagent) in the CloudInitConfigs that use it.
- **A command that fails stops the build,** and so does a package that can't be installed. The message has the
  end of the errors, where the guest agent may read files; otherwise look at the VM's console in Proxmox. The VM
  stays until the next try. For a command that may fail, write `my-command || true`.
- **Each VM still gets its own identity.** Before the VM becomes a template, the operator's script removes the SSH
  host keys, the machine ID, cloud-init's memory, network settings, leases and logs. The image's default user
  isn't made either, unless `userData` has `users`.
- **No secrets in `userData`,** nor in what it installs: they would be in every VM.
- **A change to `userData` or `diskSize` builds a new template,** which replaces the old one as with
  [a newer image](#use-a-newer-image). For newer packages from the same `userData`, change something in it, such
  as a comment with the date.

It was tested with Ubuntu 24.04, Debian 13, Rocky Linux 9 and 10, Fedora 45 and openSUSE Leap 16.1.

## Use a newer image

Change `url` and `checksum`. The old template stays in use until the new one is built on every node.
Then the operator renames it to `<name>-replaced`, and deletes it an hour later, but never while a
VMNodePool is creating VMs. VMs that exist already don't change.

With [linked clones](cloudinitconfig.md#clonemode), VMs need the template they were made from. It then stays until the
last of them is gone, and its `message` in `status.templates` names one that still needs it.

## Delete

Deleting a VMTemplate deletes its templates in Proxmox, once no CloudInitConfig selects them and no VM is a linked clone. The
operator only ever deletes templates whose description says that they belong to it.

## Conditions

| Reason of `Ready` | Meaning |
|---|---|
| `Ready` | every node has its template |
| `Building` | the message says which nodes are still to do; `status.templates` has the step of each |
| `BuildFailed` | the message has Proxmox's error, such as a checksum that doesn't match or a missing right |
| `InvalidSpec`, `InvalidUserData` | `prepare` has a mistake, which the message names |
| `NotAllowed` | the Helm value `buildTemplates` is off |
| `NameTaken` | another template has this name, for example one made by hand, or by the operator of another Kubernetes cluster that uses the same Proxmox cluster |
| `StorageNotFound`, `StorageContentMissing` | a storage doesn't exist on a node, isn't visible to the token, or doesn't allow the content type |
| `NodeNotFound`, `ProxmoxNodeOffline` | a node in `nodes` is wrong, or is offline |
| `InUse` | it is being deleted, and a CloudInitConfig still selects it |
| `Deleting` | its templates are being deleted |

Events: `TemplateBuilt`, `TemplateFailed` and `TemplateDeleted`.
