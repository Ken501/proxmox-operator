# Let nodes follow the load

This guide makes a pool of Kubernetes nodes that starts at zero. A pod that needs a node gets one, and the
node goes when it is empty. You need the operator, a template, and a CloudInitConfig and SSH key that already
work for joining VMs, as in the [Tutorial](../getting-started/tutorial.md) or
[Join machines to the cluster](join-hosts.md).

## 1. Allow it

Scaling is off by default, because the operator then reads the pods of all namespaces. Turn it on with a Helm
value:

```yaml
scaleForPendingPods: true
```

## 2. Create the pool

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: VMNodePool
metadata:
  name: batch
spec:
  cloudInitConfigRef:
    name: ubuntu
  replicas: 0                  # the smallest number of VMs
  limits:
    maxVMs: 3                  # the largest; required
  scaling:
    pendingPods: true
  disruption:
    consolidateAfter: 10m      # how long a node must be empty before it goes
  vm:
    cores: 4
    memory: 8Gi
    diskSize: 32Gi
  kubernetes:
    labels:
      workload: batch
    taints:                    # only pods that ask for this pool run on it
      - key: workload
        value: batch
        effect: NoSchedule
---
apiVersion: pvekit.dev/v1alpha1
kind: HostConfig
metadata:
  name: batch
spec:
  vmNodePoolRef:
    name: batch
  ssh:
    user: ops
    privateKeySecretRef:
      name: workers-ssh
  kubeadmJoin: {}
```

Nothing is created yet. `ScalingForPendingPods` says that the pool is ready to grow:

```bash
kubectl get vmnodepool batch -o jsonpath='{.status.conditions[?(@.type=="ScalingForPendingPods")].message}'
```

## 3. Run something that needs it

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: hello
spec:
  replicas: 1
  selector:
    matchLabels: {app: hello}
  template:
    metadata:
      labels: {app: hello}
    spec:
      nodeSelector:
        workload: batch
      tolerations:
        - key: workload
          value: batch
          effect: NoSchedule
      containers:
        - name: hello
          image: registry.k8s.io/pause:3.10
          resources:
            requests: {cpu: "1", memory: 1Gi}
```

- **The node selector** sends the pod to this pool. Without it, the pod may run on any node, and only gets a new
  one when no other has room.
- **The toleration** is needed because of the taint. Leave out both if every pod may use the pool.
- **The requests** decide how many VMs are needed. A pod without requests fits almost everywhere, so set them.

## 4. Watch it grow and shrink

```bash
kubectl get vmnodepool batch --watch
```

The pod waits for 10 seconds, then the operator adds a VM. How long that takes depends mostly on your storage:
the VM is cloned, boots and joins. Then delete the Deployment:

```bash
kubectl delete deployment hello
```

About ten minutes later, the VM is gone and the pool is back at zero.

If nothing happens, ask the pod. An event says why no VM is added for it:

```bash
kubectl describe pod -l app=hello
```

## Go further

| You want to | Use |
|---|---|
| replace nodes whose configuration or [Kubernetes version](../concepts/hostconfig.md#versions) has changed | [`outdated: Replace`](../concepts/vmnodepool.md#replacing-them) |
| also remove nodes that run only a little | [`consolidationPolicy: WhenEmptyOrUnderutilized`](../concepts/vmnodepool.md#underused-nodes) |
| allow removals only at certain times, or a few at once | [`disruption.budgets`](../concepts/vmnodepool.md#disruption) |
| protect a node or a pod from being moved | the annotation `pvekit.dev/do-not-disrupt: "true"` |
| choose which Proxmox nodes get the VMs | [`placement`](../concepts/vmnodepool.md#placement) |
| keep one node ready at all times | `replicas: 1` |
| let the operator choose between several sizes | [`scaling.sizes`](../concepts/vmnodepool.md#several-sizes) |
