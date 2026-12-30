# Join machines to the cluster

This guide turns machines into Kubernetes worker nodes with a
[HostConfig](../concepts/hostconfig.md). It takes about ten minutes, most of it waiting.

It is written for clusters made with kubeadm. With k3s or RKE2, use [`k3sJoin`](../concepts/hostconfig.md#k3sjoin) or
[`rke2Join`](../concepts/hostconfig.md#rke2join) in place of `kubeadmJoin`; the rest is the same.

## Before you start

You need:

- a cluster created with **kubeadm**. Check with
  `kubectl -n kube-public get configmap cluster-info`;
- the operator [installed](../getting-started/installation.md) in the namespace
  `proxmox-operator`;
- one or more machines running **Debian, Ubuntu, Rocky Linux, AlmaLinux, Fedora or openSUSE Leap** ([details](../concepts/hostconfig.md#distributions)),
  with Python 3 and an SSH server. For
  other systems, see [Other distributions](#other-distributions);
- on each machine, a user with **passwordless sudo** whose `authorized_keys` you can edit;
- these connections open:

| From | To | Port |
|---|---|---|
| the cluster's pods | the machines | 22 (SSH) |
| the machines | the API server | 6443, or the port in `cluster-info` |
| the machines | the internet | 443, for packages and images |

Your network plugin needs its own ports between nodes; see its documentation.

## 1. Create an SSH key

Use a key made for this, not your own:

```bash
ssh-keygen -t ed25519 -N '' -C proxmox-operator -f ./operator-ssh
```

Add the public key to each machine:

```bash
ssh-copy-id -i ./operator-ssh.pub ops@192.0.2.21
```

For VMs the operator creates, put the public key in the CloudInitConfig instead, and
cloud-init installs it:

```yaml
spec:
  user: ops
  sshAuthorizedKeys:
    - ssh-ed25519 AAAA... proxmox-operator
```

## 2. Store the private key in a Secret

```bash
kubectl -n proxmox-operator create secret generic workers-ssh \
  --type=kubernetes.io/ssh-auth --from-file=ssh-privatekey=./operator-ssh
```

Then delete `./operator-ssh` or move it to your password manager.

## 3. Create the HostConfig

For machines you already have:

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: HostConfig
metadata:
  name: workers
spec:
  hosts:
    - name: worker-1
      address: 192.0.2.21
    - name: worker-2
      address: 192.0.2.22
  ssh:
    user: ops
    privateKeySecretRef:
      name: workers-ssh
  kubeadmJoin:
    labels:
      workload: general
```

For every VM of a VMNodePool, now and later, replace `hosts` with:

```yaml
  vmNodePoolRef:
    name: workers
```

Leave `kubernetes` out of the pool's CloudInitConfig: joining through cloud-init is a
separate, planned feature.

```bash
kubectl apply -f workers.yaml
```

## 4. Watch it work

```bash
kubectl get hostconfig workers --watch
```

`READY` turns `True` once every node is Ready. Follow Ansible's output with the Job named
in the condition:

```bash
kubectl get hostconfig workers -o jsonpath='{.status.conditions[0].message}'
kubectl -n proxmox-operator logs -f job/hostconfig-workers-1
```

Then look at the new nodes:

```bash
kubectl get nodes -L workload
```

## Configure more than Kubernetes

Playbooks run before the join. For example, to install the NFS client on every node:

```yaml
spec:
  playbooks:
    - inline: |
        - hosts: all
          tasks:
            - name: Install the NFS client
              ansible.builtin.apt:
                name: nfs-common
                update_cache: true
```

Adding or changing a playbook runs it on nodes that already joined too, all at once and without
draining them. To go through them in steps, set
[`rollout`](../concepts/hostconfig.md#rollout). Avoid tasks that restart the machine or containerd: they
disturb the pods running there.

## Other distributions

`installPackages` supports [Debian, Ubuntu, Rocky Linux, AlmaLinux, Fedora and openSUSE Leap](../concepts/hostconfig.md#distributions). For others, set it to `false` and
install containerd (with the systemd cgroup driver), kubeadm and kubelet in the image or a
playbook. Their minor version must not be newer than the control plane's.

```yaml
  kubeadmJoin:
    installPackages: false
```

## Verify the hosts' keys

For machines you list, the operator accepts any host key without `knownHosts`. (It learns the keys
of its own VMs [through Proxmox](../concepts/hostconfig.md#ssh-required).) To check them, collect the keys
over a network you trust:

```bash
ssh-keyscan -t ed25519 192.0.2.21 192.0.2.22
```

and paste the output into the HostConfig:

```yaml
  ssh:
    knownHosts: |
      192.0.2.21 ssh-ed25519 AAAA...
      192.0.2.22 ssh-ed25519 AAAA...
```

## Remove a joined host

Take the machine out of the HostConfig first, then remove its node:

```bash
kubectl drain worker-2 --ignore-daemonsets --delete-emptydir-data
kubectl delete node worker-2
ssh ops@192.0.2.22 sudo kubeadm reset
```

`--delete-emptydir-data` deletes the data in the pods' `emptyDir` volumes on that node.
Without `kubeadm reset`, the machine still counts as joined and won't join again.

## When something goes wrong

| What you see | Likely cause |
|---|---|
| `SecretNotFound` | the Secret isn't in the operator's namespace, or its key isn't `ssh-privatekey` |
| `couldn't connect over SSH` | wrong address, user or key, or a firewall. Try the same login from a pod |
| `Running`, but the Job's pod is `Pending` | no node accepts it: see [Running on the control plane](../reference/configuration.md#running-on-the-control-plane) |
| `Missing sudo password` in the log | the user has no passwordless sudo |
| `refused: its SSH host key isn't a known one` | nothing was configured on it. The host's key isn't the one in `knownHosts`, or another machine answers at its address; the log shows the key it sent. For a VM of a VMNodePool: its keys were replaced after the operator learned them; shut the VM down, and the operator starts it again and learns the new ones |
| `the run ended without a result` | the Job hit `timeout`, or its image couldn't be pulled: `kubectl -n proxmox-operator describe job <job>` |
| kubeadm preflight errors | the log lists them: too little memory or CPU, or a port in use |
| `NodesNotReady` for minutes | the network plugin isn't running on the node: `kubectl describe node <node>` |

A failed host is tried again after ten minutes. To retry now:

```bash
kubectl annotate hostconfig workers pvekit.dev/rerun="$(date +%s)" --overwrite
```
