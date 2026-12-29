# Tutorial: from a template to Kubernetes nodes

You'll create two VMs from Kubernetes, look at what the operator did, turn the VMs into
nodes of your cluster, break something to see it repaired, and clean up.

## What you need

| What | How to check |
|---|---|
| Everything in the [prerequisites](installation.md#prerequisites) | the list there |
| A cluster made with kubeadm | `kubectl -n kube-public get configmap cluster-info` |
| `kubectl` with administrator access to it | `kubectl auth can-i '*' '*'` prints `yes` |
| Room for two VMs of 2 cores and 4 GiB each | the Proxmox web UI |

The examples use a template named `ubuntu-24.04`, the storage `local-lvm` and the bridge `vmbr0`. Replace them with
yours.

## 1. Install the operator

Follow [Install the operator](installation.md), which also creates the Proxmox token. When
you're done, this shows two pods that are `Running`:

```bash
kubectl -n proxmox-operator get pods
```

## 2. Create an SSH key

Later the operator logs in to the VMs with this key. The public half
goes into the VMs, and the private half into a Kubernetes Secret.

```bash
ssh-keygen -t ed25519 -N '' -C proxmox-operator -f ./operator-ssh
kubectl -n proxmox-operator create secret generic workers-ssh \
  --type=kubernetes.io/ssh-auth --from-file=ssh-privatekey=./operator-ssh
cat ./operator-ssh.pub
```

Copy the line the last command prints.

## 3. Describe how the VMs are built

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

## 4. Create two VMs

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
    cpuType: x86-64-v2-AES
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

## 5. Turn them into Kubernetes nodes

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

## 6. Run something on them

```bash
kubectl create deployment hello --image=registry.k8s.io/pause:3.10 --replicas=2
kubectl patch deployment hello -p '{"spec":{"template":{"spec":{"nodeSelector":{"workload":"tutorial"}}}}}'
kubectl get pods -l app=hello -o wide
```

The `NODE` column shows your new VMs. `workload: tutorial` is the label from step 4.

## 7. Watch it repair itself

In the Proxmox web UI, stop one of the two VMs and choose *Remove*. The operator checks
Proxmox every five minutes, so within that time:

```bash
kubectl get events --field-selector involvedObject.name=workers --watch
```

shows `VMDisappeared`, then a new VM being created. The HostConfig joins it without any
action from you.

The operator also deletes the Kubernetes node of the VM you removed.

## 8. Clean up

The order matters: stop using the nodes, then delete the VMs.

```bash
kubectl delete deployment hello
kubectl delete hostconfig workers
kubectl delete vmnodepool workers
kubectl delete cloudinitconfig ubuntu
kubectl -n proxmox-operator delete secret workers-ssh
```

`kubectl delete vmnodepool` waits until the nodes are drained and the VMs and their disks are
gone from Proxmox.

## What you learned

- A **CloudInitConfig** is a recipe, a **VMNodePool** keeps a number of VMs made from it,
  and a **HostConfig** sets up what runs on them.
- `kubectl describe` and the `Ready` condition tell you what the operator is doing.
- The operator keeps reality in line with what you wrote.

Next: [Let nodes follow the load](../guides/scale-with-the-load.md),
[How it works](../concepts/overview.md),
[Join machines you already have](../guides/join-hosts.md), or
[Operate it](../operations.md).
