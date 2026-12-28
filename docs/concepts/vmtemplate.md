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
  storage: local-lvm
  imageStorage: operator-images
```

In Proxmox, the template gets the name of the VMTemplate. A [CloudInitConfig](cloudinitconfig.md)
selects it like any other:

```yaml
  template:
    name: ubuntu-24.04
```

## Turn it on

It is off by default, since the Proxmox token needs more rights for it. Run this as `root` on a
Proxmox node, with the values from [the installation](../getting-started/installation.md#1-create-the-proxmox-token):

```bash
POOL=proxmox-operator
USER=proxmox-operator@pve
IMAGE_STORAGE=operator-images

pvesm add dir "$IMAGE_STORAGE" --path /var/lib/proxmox-operator/images --content import
pveum role add ProxmoxOperatorDownload --privs "Sys.AccessNetwork"

pveum acl modify /nodes --users "$USER" --roles ProxmoxOperatorDownload
pveum acl modify "/pool/$POOL" --users "$USER" --roles ProxmoxOperatorTemplate
pveum acl modify "/storage/$IMAGE_STORAGE" --users "$USER" --roles ProxmoxOperatorISO
```

Then set the Helm value `buildTemplates` to `true`. If you installed the operator before it had
VMTemplates, apply the chart's CRDs first: `helm upgrade` doesn't add them.

The storage for images needs room for one image on each node while a template is built. Use one only
for this, since the operator may delete everything on it.

## Fields

| Field | Meaning |
|---|---|
| `image.url` | where a Proxmox node downloads the image; `https` only |
| `image.checksum` | `sha256:` or `sha512:` and the digits. Required: an image that doesn't match is never used |
| `image.format` | `qcow2` (default), `raw` or `vmdk`. Most cloud images are qcow2, also when they are called `.img` |
| `storage` | storage for the template's disk. It can't be changed: create another VMTemplate |
| `imageStorage` | storage for the download, with the content type `import` |
| `nodes` | the Proxmox nodes that get a template. By default one node if `storage` is shared, and otherwise every node that has it |

Use a URL that names a release. Behind a URL such as `.../current/...` the image changes, and then
the checksum doesn't match any more.

## What happens

For one node after the other, the operator

1. lets the node download the image, and Proxmox check it;
2. makes a VM of it in its resource pool, with a serial console and the guest agent turned on;
3. turns the VM into a template, and deletes the download.

`Ready` is true once every node has its template. A build that fails is tried again after 15
minutes, or at once when you change the VMTemplate. If the operator restarts, it goes on where it was.

The image is used as it is. Cloud images usually don't have the QEMU guest agent, so leave
[`installGuestAgent`](cloudinitconfig.md#installguestagent) on.

## Use a newer image

Change `url` and `checksum`. The old template stays in use until the new one is built on every node.
Then the operator renames it to `<name>-replaced`, and deletes it an hour later, but never while a
VMNodePool is creating VMs. VMs that exist already don't change: they are full copies.

## Delete

Deleting a VMTemplate deletes its templates in Proxmox, once no CloudInitConfig selects them. The
operator only ever deletes templates whose description says that they belong to it.

## Conditions

| Reason of `Ready` | Meaning |
|---|---|
| `Ready` | every node has its template |
| `Building` | the message says which nodes are still to do; `status.templates` has the step of each |
| `BuildFailed` | the message has Proxmox's error, such as a checksum that doesn't match or a missing right |
| `NotAllowed` | the Helm value `buildTemplates` is off |
| `NameTaken` | another template has this name, for example one made by hand |
| `StorageNotFound`, `StorageContentMissing` | a storage doesn't exist on a node, isn't visible to the token, or doesn't allow the content type |
| `NodeNotFound`, `ProxmoxNodeOffline` | a node in `nodes` is wrong, or is offline |
| `InUse` | it is being deleted, and a CloudInitConfig still selects it |
| `Deleting` | its templates are being deleted |

Events: `TemplateBuilt`, `TemplateFailed` and `TemplateDeleted`.
