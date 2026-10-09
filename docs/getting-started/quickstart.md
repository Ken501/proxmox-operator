# Quickstart

This creates a pool of two plain Ubuntu VMs. You need the operator
[installed](installation.md) and an Ubuntu cloud image template in Proxmox.

## 1. Describe how VMs are built

A [CloudInitConfig](../concepts/cloudinitconfig.md) names the template, where disks
and cloud-init ISOs go, the network, and what cloud-init does on first boot.

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: CloudInitConfig
metadata:
  name: ubuntu
spec:
  template:
    name: ubuntu-24.04          # name (or vmid) of your template
  storage: local-lvm            # where the VMs' disks go
  isoStorage: operator-cloudinit
  network:
    bridge: vmbr0
    vlan: 20                    # leave out for untagged
  sshAuthorizedKeys:
    - ssh-ed25519 AAAA... you@example.com
  userData: |
    #cloud-config
    package_update: true
    packages:
      - nginx
```

```bash
kubectl apply -f cloudinitconfig.yaml
kubectl get cloudinitconfigs
```

```text
NAME     TEMPLATE       STORAGE     READY   AGE
ubuntu   ubuntu-24.04   local-lvm   True    5s
```

If `READY` is `False`, the condition says why:

```bash
kubectl get cloudinitconfig ubuntu -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
```

The most common causes are a template or storage the token has no grant for; see
[Prepare Proxmox](proxmox-setup.md#adding-templates-storages-or-vlans-later).

## 2. Ask for VMs

A [VMNodePool](../concepts/vmnodepool.md) is a pool of identical VMs built from a
CloudInitConfig.

```yaml
apiVersion: pvekit.dev/v1alpha1
kind: VMNodePool
metadata:
  name: web
spec:
  cloudInitConfigRef:
    name: ubuntu
  replicas: 2
  vm:
    cores: 2
    memory: 4Gi
    diskSize: 32Gi
  placement:
    nodes: [pve1, pve2]         # leave out to use any node
```

```bash
kubectl apply -f vmnodepool.yaml
kubectl get vmnodepools
```

```text
NAME   CONFIG   REPLICAS   VMS   READY   AGE
web    ubuntu   2          2     2       3m
```

Each VM is named after the node pool with a random suffix (`web-7xk2p`), lives in the
operator's Proxmox pool, and is listed in the node pool's status. The node pool's events show
each step:

```bash
kubectl get vmnodepool web -o yaml
kubectl describe vmnodepool web
```

```text
Events:
  Type    Reason    From              Message
  Normal  Creating  proxmox-operator  cloning template 9000 to VM web-7xk2p (VMID 8001) on pve1
  Normal  Started   proxmox-operator  started VM web-7xk2p (VMID 8001) on pve1
  Normal  Ready     proxmox-operator  VM web-7xk2p (VMID 8001) is up on pve1 at 192.0.2.21
```

The VMs get their addresses from DHCP, with their name as hostname, and accept the
SSH keys of the CloudInitConfig. Cloud-init installs the QEMU guest agent, which
reports the addresses; they are in the status:

```bash
kubectl get vmnodepool web -o jsonpath='{range .status.vms[*]}{.name}{"\t"}{.addresses}{"\n"}{end}'
```

## 3. Scale and clean up

```bash
kubectl scale vmnodepool web --replicas 3   # one more VM
kubectl delete vmnodepool web               # deletes the VMs, then the node pool
```

## Next

- Join the VMs to Kubernetes and let the operator add nodes for pending pods: see
  [CloudInitConfig → Joining Kubernetes](../concepts/cloudinitconfig.md#joining-kubernetes)
  and [VMNodePool → Scaling for pending pods](../concepts/vmnodepool.md#scaling-for-pending-pods).
- [How it works](../concepts/overview.md)
