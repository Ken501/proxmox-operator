# Install the operator

## Prerequisites

This documentation covers the operator only. It assumes that you know Proxmox VE and Kubernetes, and that both
already run:

**Proxmox VE**

- A working Proxmox VE, a single server or a cluster, in a [version and on hardware](#proxmox-ve-and-hardware)
  that the operator is tested with, and `root` on it to create the token.
- A VM template with **cloud-init**, such as one made from a distribution's cloud image. The operator can
  also [build it](../concepts/vmtemplate.md) for you. Its machine ID must be
  empty, as it is in a cloud image that was never started.
- A storage for the VMs' disks, and a network where VMs get an address from **DHCP**, with more free addresses
  than VMs you plan, or a [range of static addresses](../concepts/cloudinitconfig.md#static-addresses).

**Kubernetes**

- A running cluster with a [version the operator is tested with](#kubernetes-versions). To join VMs as nodes, it
  must be made with **kubeadm**, **k3s** or **RKE2**, the only ones supported so far.
- **At least one control plane node, better two or more.** You create and manage these; the operator only manages
  workers. With two, one replica of the operator runs on each.
- **etcd**, which is yours too. Running it outside the control plane nodes is recommended, but up to you. If the
  cluster must survive the loss of a machine, etcd needs at least three members, wherever they run.
- Network connections from the pods to the Proxmox VE API (HTTPS, usually port 8006) and to the VMs (SSH, port
  22), and from the VMs to the Kubernetes API server.

**Your computer**

- `kubectl` with administrator access to the cluster.
- [Helm](https://helm.sh) 3.8 or later.

### Proxmox VE and hardware

| | Status |
|---|---|
| Proxmox VE 8.4 on x86-64 (Intel or AMD) | tested: on a real cluster |
| Proxmox VE 9.3 on x86-64 | tested on **one node in a VM**: building templates (also with `prepare`), VMs from full and linked clones, extra disks, networks, addresses, the firewall and the web page. **Not tested:** a cluster of several nodes, joining VMs to Kubernetes, and long-term use. Needs v0.78.5 or later |
| other versions of Proxmox VE 8 and 9 | **not tested** |
| arm64 servers, which Proxmox VE supports since 9.2 | **not tested**, and [scaling for pending pods](../concepts/vmnodepool.md#scaling) doesn't work there yet: it expects x86-64 nodes |

The operator's image is also built for arm64, but has never been tested there. If you have arm64 servers and want
to help, [this issue](https://github.com/Ken501/proxmox-operator/issues/246) says what to look at.

### Kubernetes versions

| Kubernetes | Status |
|---|---|
| 1.36 | tested: automated tests, and on a real cluster |
| 1.35 and older | **not tested**: it may install and still not work as described |
| 1.37 and newer | not tested yet: added here once it is |

`kubectl version` shows yours. On a version that isn't tested, try the operator on a cluster you
can afford to break first. If you find a problem, or that it works, please open an
[issue](https://github.com/Ken501/proxmox-operator/issues) with your version. The chart also
says so when it's installed on a version that isn't tested.

## 1. Create the Proxmox token

The operator needs a user with a token, a resource pool for its VMs, and a small storage for cloud-init ISOs. Run
this as `root` on any Proxmox node, with your own values at the top:

```bash
POOL=proxmox-operator          # resource pool for the operator's VMs
USER=proxmox-operator@pve      # the operator's user
TEMPLATES="9000"               # VMIDs of your templates, separated by spaces
DISK_STORAGE=local-lvm         # storage for the VMs' disks
ISO_STORAGE=operator-cloudinit # storage for cloud-init ISOs (created below)
BRIDGE=vmbr0                   # bridge the VMs attach to
VLAN=                          # their VLAN tag, or empty for untagged
AGENT_PRIV="VM.Monitor"        # Proxmox VE 8; on 9: "VM.GuestAgent.Audit VM.GuestAgent.FileRead"

pveum pool add "$POOL"
pvesm add dir "$ISO_STORAGE" --path /var/lib/proxmox-operator/cloudinit --content iso

pveum role add ProxmoxOperatorVM --privs "VM.Allocate VM.Audit VM.Config.CDROM VM.Config.CPU VM.Config.Cloudinit VM.Config.Disk VM.Config.HWType VM.Config.Memory VM.Config.Network VM.Config.Options VM.PowerMgmt Pool.Audit $AGENT_PRIV"
pveum role add ProxmoxOperatorTemplate --privs "VM.Audit VM.Clone"
pveum role add ProxmoxOperatorDisk --privs "Datastore.AllocateSpace Datastore.Audit"
pveum role add ProxmoxOperatorISO --privs "Datastore.Allocate Datastore.AllocateTemplate Datastore.Audit"
pveum role add ProxmoxOperatorNetwork --privs "SDN.Use"
pveum role add ProxmoxOperatorNodeAudit --privs "Sys.Audit"

pveum user add "$USER"
pveum acl modify "/pool/$POOL" --users "$USER" --roles ProxmoxOperatorVM
for id in $TEMPLATES; do
  pveum acl modify "/vms/$id" --users "$USER" --roles ProxmoxOperatorTemplate
done
pveum acl modify "/storage/$DISK_STORAGE" --users "$USER" --roles ProxmoxOperatorDisk
pveum acl modify "/storage/$ISO_STORAGE" --users "$USER" --roles ProxmoxOperatorISO
pveum acl modify "/sdn/zones/localnetwork/$BRIDGE${VLAN:+/$VLAN}" --users "$USER" --roles ProxmoxOperatorNetwork
pveum acl modify /nodes --users "$USER" --roles ProxmoxOperatorNodeAudit

pveum user token add "$USER" operator --privsep 0
```

The last command prints the token's secret **once**: keep it for the next step. These are all the rights the
operator needs. [Permissions of the Proxmox token](../security.md#permissions-of-the-proxmox-token) says what each
one is for.

### Adding templates, storages or VLANs later

Each new template, disk storage or VLAN needs its own grant, for example:

```bash
pveum acl modify /vms/9001 --users proxmox-operator@pve --roles ProxmoxOperatorTemplate
```

Until then, CloudInitConfigs that use it report `TemplateNotFound` or `StorageNotFound`, since the token can't see
it. [PCI devices](../concepts/vmnodepool.md#pci-devices) need a grant as well.

## 2. Create the namespace and the credentials Secret

The operator's pod meets the **restricted** Pod Security Standard, so the namespace can
enforce it ([Security](../security.md) explains every setting):

```bash
kubectl create namespace proxmox-operator
kubectl label namespace proxmox-operator \
  pod-security.kubernetes.io/enforce=restricted \
  pod-security.kubernetes.io/enforce-version=latest
```

The chart never creates the Secret, so the token secret stays out of Helm values and
release history. Create it however you manage secrets (Sealed Secrets, External
Secrets, SOPS); with plain kubectl:

```bash
kubectl -n proxmox-operator create secret generic proxmox-credentials \
  --from-literal=tokenID='proxmox-operator@pve!operator' \
  --from-literal=tokenSecret='<the token secret>'
```

## 3. Install the chart

```bash
helm install proxmox-operator oci://ghcr.io/ken501/charts/proxmox-operator \
  --namespace proxmox-operator \
  --set proxmox.url=https://pve.example.com:8006 \
  --set proxmox.existingSecret=proxmox-credentials
```

Add `--version X.Y.Z` to pin a release; the [releases page](https://github.com/Ken501/proxmox-operator/releases)
lists them. The chart installs the CRDs from its `crds/` directory.

### Self-signed certificates

Proxmox uses a self-signed certificate unless you installed another. Give the operator
the CA that signed it (on a node, `/etc/pve/pve-root-ca.pem`):

```bash
kubectl -n proxmox-operator create configmap proxmox-ca --from-file=ca.crt=pve-root-ca.pem
helm upgrade proxmox-operator oci://ghcr.io/ken501/charts/proxmox-operator \
  --namespace proxmox-operator --reuse-values --set proxmox.caConfigMap=proxmox-ca
```

`--set proxmox.insecureSkipVerify=true` turns verification off instead; avoid it outside
of tests.

### Running as another UID and GID

The pod runs as UID and GID 65532 by default. To use others, or to let the platform
assign them (OpenShift), see [Security → Running as another UID and GID](../security.md#running-as-another-uid-and-gid).

## 4. Check it

```bash
kubectl -n proxmox-operator get pods
kubectl -n proxmox-operator logs deploy/proxmox-operator | grep -i proxmox
```

A working install logs `connected to Proxmox VE` with the version. An error there names
the problem: a wrong URL, a certificate the operator doesn't trust, or a token Proxmox
rejects (`401 invalid token value`).

Then follow the [Quickstart](quickstart.md).

## Where the operator runs

The operator must not run on a node it manages, or it could delete its own VM. The
chart's default affinity keeps it off nodes labelled `pvekit.dev/vmnodepool`, the label
every node the operator creates carries. If you replace `affinity`, keep that rule.

By default it prefers the control plane, with two replicas on different nodes when possible; see
[High availability](../operations.md#high-availability). To allow no other nodes, which is best when the operator's
VMs will be your only workers, see
[Running on the control plane](../reference/configuration.md#running-on-the-control-plane).

## Upgrading

```bash
helm upgrade proxmox-operator oci://ghcr.io/ken501/charts/proxmox-operator \
  --namespace proxmox-operator --reuse-values --version X.Y.Z
```

**Helm doesn't upgrade CRDs** from a chart's `crds/` directory. Apply them first when a
release changes them (its notes say so):

```bash
helm pull oci://ghcr.io/ken501/charts/proxmox-operator --version X.Y.Z --untar
kubectl apply --server-side -f proxmox-operator/crds/
```

GitOps tools that render the chart (Argo CD, Flux) apply the CRDs on every sync, so
this step isn't needed with them.

## Uninstalling

```bash
helm uninstall proxmox-operator --namespace proxmox-operator
```

This leaves the CRDs, your CloudInitConfigs and VMNodePools, and every VM in place. To
remove the VMs too, delete the VMNodePools first and wait for them to disappear.

## Next

- [Quickstart](quickstart.md)
- [Configuration reference](../reference/configuration.md)
