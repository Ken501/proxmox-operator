# Tutorial: from a template to Kubernetes nodes

You'll create two VMs from Kubernetes, look at what the operator did, turn the VMs into
nodes of your cluster, break something to see it repaired, and clean up.

New to these ideas? Read the [Introduction](../introduction.md) first. For a cluster you'll
keep, also read [Plan your cluster](plan-your-cluster.md).

## What you need

| What | How to check |
|---|---|
| A Proxmox VE 8 or later server, and `root` on it | `pveversion` |
| A Kubernetes cluster made with kubeadm, whose pods can reach Proxmox | `kubectl -n kube-public get configmap cluster-info` |
| `kubectl` with administrator access to it | `kubectl auth can-i '*' '*'` prints `yes` |
| [Helm](https://helm.sh) 3.8 or later | `helm version` |
| Room for two VMs of 2 cores and 4 GiB each | the Proxmox web UI |
| A network with DHCP where the VMs reach the Kubernetes API server | |

The commands run in two places. Each step says which: **Proxmox** (a root shell on a
Proxmox node) or **your computer**.

## 1. Make a VM template

*On Proxmox.* A template is a VM that is only used to make copies. This makes one from
Ubuntu's official cloud image. Skip it if you have one.

```bash
wget https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img
qm create 9000 --name ubuntu-24.04 --memory 2048 --cores 2 \
  --net0 virtio,bridge=vmbr0 --scsihw virtio-scsi-pci
qm set 9000 --scsi0 local-lvm:0,import-from="$PWD/noble-server-cloudimg-amd64.img"
qm set 9000 --boot order=scsi0 --serial0 socket --vga serial0
qm template 9000
```

`9000` is the template's *VMID*, the number Proxmox knows it by. Use another if it's
taken. `local-lvm` and `vmbr0` are Proxmox's default storage and network names; replace
them if yours differ.

## 2. Give the operator access to Proxmox

*On Proxmox.* Follow [Prepare Proxmox](proxmox-setup.md). It creates a user that can only
manage VMs in one pool. You end up with a token ID and a token secret.

## 3. Install the operator

*On your computer.* Follow [Install the operator](installation.md). When you're done,
this shows one pod that is `Running`:

```bash
kubectl -n proxmox-operator get pods
```

## 4. Create an SSH key

*On your computer.* Later the operator logs in to the VMs with this key. The public half
goes into the VMs, and the private half into a Kubernetes Secret.

```bash
ssh-keygen -t ed25519 -N '' -C proxmox-operator -f ./operator-ssh
kubectl -n proxmox-operator create secret generic workers-ssh \
  --type=kubernetes.io/ssh-auth --from-file=ssh-privatekey=./operator-ssh
cat ./operator-ssh.pub
```

Copy the line the last command prints.

## 5. Describe how the VMs are built

Save this as `config.yaml`, with your public key in it:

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
  user: ops
  sshAuthorizedKeys:
    - ssh-ed25519 AAAA... proxmox-operator
```

```bash
kubectl apply -f config.yaml
kubectl get cloudinitconfigs
```

```text
NAME     TEMPLATE       STORAGE     READY   AGE
ubuntu   ubuntu-24.04   local-lvm   True    5s
```

`READY` is `True` when the operator found the template and storages. Nothing has been
created yet: this is only the recipe. If it's `False`, see
[Troubleshooting](../troubleshooting.md#cloudinitconfig-isnt-ready).

## 6. Create two VMs

Save this as `pool.yaml`:

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: VMNodePool
metadata:
  name: workers
spec:
  cloudInitConfigRef:
    name: ubuntu
  replicas: 2
  vm:
    cores: 2
    memory: 4Gi
    diskSize: 32Gi
  kubernetes:
    labels:
      workload: tutorial
```

```bash
kubectl apply -f pool.yaml
kubectl get vmnodepools --watch
```

Wait until the ready count is 2, which takes a few minutes, then stop with `Ctrl+C`. In
the Proxmox web UI you'll see two VMs with names such as `workers-7xk2p`. See what
happened:

```bash
kubectl describe vmnodepool workers
```

The events at the end list each step: a clone, a start, and "is up" with the address.

## 7. Turn them into Kubernetes nodes

Save this as `hosts.yaml`:

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: HostConfig
metadata:
  name: workers
spec:
  vmNodePoolRef:
    name: workers
  ssh:
    user: ops
    privateKeySecretRef:
      name: workers-ssh
  kubeadmJoin: {}
```

```bash
kubectl apply -f hosts.yaml
kubectl get hostconfigs --watch
```

The operator starts a Job that logs in to both VMs, installs what Kubernetes needs and
joins them. Watch it work in a second terminal:

```bash
kubectl -n proxmox-operator logs -f job/hostconfig-workers-1
```

When `READY` is `True`, your cluster has two more nodes:

```bash
kubectl get nodes -l pvekit.dev/vmnodepool=workers
```

## 8. Run something on them

```bash
kubectl create deployment hello --image=registry.k8s.io/pause:3.10 --replicas=2
kubectl patch deployment hello -p '{"spec":{"template":{"spec":{"nodeSelector":{"workload":"tutorial"}}}}}'
kubectl get pods -l app=hello -o wide
```

The `NODE` column shows your new VMs. `workload: tutorial` is the label from step 6.

## 9. Watch it repair itself

In the Proxmox web UI, stop one of the two VMs and choose *Remove*. The operator checks
Proxmox every five minutes, so within that time:

```bash
kubectl get events --field-selector involvedObject.name=workers --watch
```

shows `VMDisappeared`, then a new VM being created. The HostConfig joins it without any
action from you.

The deleted VM's node stays in the list as `NotReady`. Removing it is
[planned](../../ROADMAP.md); for now, delete it yourself:

```bash
kubectl get nodes
kubectl delete node <name of the NotReady node>
```

## 10. Clean up

The order matters: stop using the nodes, then delete the VMs.

```bash
kubectl delete deployment hello
kubectl delete hostconfig workers
kubectl drain -l pvekit.dev/vmnodepool=workers --ignore-daemonsets
kubectl delete nodes -l pvekit.dev/vmnodepool=workers
kubectl delete vmnodepool workers
kubectl delete cloudinitconfig ubuntu
kubectl -n proxmox-operator delete secret workers-ssh
```

`kubectl delete vmnodepool` waits until the VMs and their disks are gone from Proxmox.

## What you learned

- A **CloudInitConfig** is a recipe, a **VMNodePool** keeps a number of VMs made from it,
  and a **HostConfig** sets up what runs on them.
- `kubectl describe` and the `Ready` condition tell you what the operator is doing.
- The operator keeps reality in line with what you wrote.

Next: [How it works](../concepts/overview.md),
[Join machines you already have](../guides/join-hosts.md), or
[Operate it](../operations.md).
