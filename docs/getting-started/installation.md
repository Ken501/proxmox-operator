# Install the operator

## Prerequisites

- A Kubernetes cluster that can reach the Proxmox VE API (HTTPS, usually port 8006), with a
  [version the operator is tested with](#kubernetes-versions).
- To join machines to the cluster: a cluster made with **kubeadm**, the only bootstrap method
  supported so far. VMs and Ansible playbooks work with any cluster.
- [Helm](https://helm.sh) 3.8 or later.
- The API token from [Prepare Proxmox](proxmox-setup.md).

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

## 1. Create the namespace and the credentials Secret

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

## 2. Install the chart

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

## 3. Check it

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

By default it prefers the control plane, with two replicas on different nodes when possible.
[Plan your cluster](plan-your-cluster.md#where-the-operator-runs) has more.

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
