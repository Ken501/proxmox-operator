# HostConfig

A HostConfig configures machines over SSH with [Ansible](https://docs.ansible.com/) and
can join them to your cluster with kubeadm, k3s or RKE2. The machines are the VMs of a
[VMNodePool](vmnodepool.md), or any hosts you list: VMs made by hand, or physical servers.

- **Scope:** cluster
- **Short name:** `hc` (`kubectl get hc`)
- **Field reference:** [API reference → HostConfig](../reference/api.md#hostconfig)
- **Step by step:** [Join machines to the cluster](../guides/join-hosts.md)

## When to use it

Cloud-init (in a [CloudInitConfig](cloudinitconfig.md)) and a HostConfig both set up a
machine. They differ in when they act:

| | Cloud-init | HostConfig |
|---|---|---|
| Runs | once, on first boot | when a host is new, and again when the configuration changes |
| Works on | VMs the operator creates | any machine reachable over SSH |
| Reports | nothing back | the result for each host, in the status |
| Needs | nothing | an SSH login with passwordless sudo, and Python 3 on the host |

A common split is a small cloud-init that creates the user and its SSH key, and a
HostConfig for everything after that.

## Example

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
  playbooks:
    - inline: |
        - hosts: all
          tasks:
            - name: Set the time zone
              community.general.timezone:
                name: UTC
  kubeadmJoin: {}
```

```console
$ kubectl get hostconfigs
NAME      HOSTS   READY   REASON   AGE
workers   3/3     True    Ready    12m
```

## Fields

### `hosts` or `vmNodePoolRef` (exactly one)

`hosts` lists machines, up to 200:

| Field | Default | Meaning |
|---|---|---|
| `name` | required | the Ansible inventory name and, with `kubeadmJoin`, the node name; a DNS label |
| `address` | required | IP address or DNS name |
| `port` | `22` | SSH port |

`vmNodePoolRef.name` follows a VMNodePool instead: each VM is configured once it is
`Ready`, at the first address its guest agent reports, and so are VMs the pool adds later.
If a VM gets another address, the operator follows it without configuring the VM again.

### `ssh` (required)

| Field | Default | Meaning |
|---|---|---|
| `user` | required | login user; unless it's `root`, it needs passwordless `sudo` |
| `privateKeySecretRef.name` | required | Secret in the operator's namespace that holds the private key |
| `privateKeySecretRef.key` | `ssh-privatekey` | the key in that Secret |
| `knownHosts` | none | the hosts' public keys, in the format of an OpenSSH `known_hosts` file |

The private key must have no passphrase. Create its Secret with:

```bash
kubectl -n proxmox-operator create secret generic workers-ssh \
  --type=kubernetes.io/ssh-auth --from-file=ssh-privatekey=./id_ed25519
```

**VMs of a VMNodePool** need no `knownHosts`. The operator reads each VM's public host keys
through Proxmox, which nobody on the VMs' network can change, and a run accepts only these. They
are in `status.vms[].hostKeys` of the VMNodePool, also for people who log in themselves. A VM is
configured once its keys are known, normally right after it is `Ready`.

- When the keys can't be known, `hostKeysMessage` says why, and any key is accepted from that VM.
  On Proxmox VE 9 this needs the permission `VM.GuestAgent.FileRead`; on 8, the one for reading
  addresses is enough. A VM that doesn't
  tell its key is waited for up to `vmReadyTimeout` (30 minutes by default) first,
  but only once: not again after a restart.
- Rocky Linux, AlmaLinux and Fedora don't let the guest agent read files. There, the VM tells its
  key itself at each start: cloud-init runs a small script that mounts an empty, read-only file
  system of 1 MiB below `/run/pvekit`, with the public key as the directory's name, and the agent
  lists it with the VM's other mounts. Only root in the VM can do that. VMs made before the operator
  could do this don't have the script; replace them to get it.
- The keys are read again after the VM was powered off. If a playbook replaces a VM's host keys,
  shut the VM down: the operator starts it again and learns the new ones.
- A machine that answers with another key is refused, and nothing is configured on it. Its message in
  `status.hosts` says so after a few minutes: the Job tries three times.

**Machines you list in `hosts`**: without `knownHosts` any host key is accepted, so nothing detects
a machine that impersonates one. Set it when the network between the cluster and the hosts isn't
trusted. When it is set, VMs whose keys aren't known are refused too.

### `files`

Files to copy to every host before the playbooks run, such as certificates, up to 100:

```yaml
spec:
  files:
    - path: /etc/etcd-client/ca.crt
      secretRef: {name: etcd-client, key: ca.crt}
      mode: "0644"
    - path: /etc/etcd-client/client.key
      secretRef: {name: etcd-client, key: tls.key}
```

| Field | Default | Meaning |
|---|---|---|
| `path` | required | absolute path on the host; missing directories are created, an existing file is replaced |
| `secretRef` or `configMapRef` | one is required | `name` and `key` of the content, in the operator's namespace |
| `owner`, `group` | `root` | must exist on the host |
| `mode` | `"0600"` | permissions, in octal with a leading `0` |

A changed Secret or ConfigMap copies the files and runs the playbooks again. A file you
remove from the list stays on the hosts.

**Joining needs none of etcd's certificates**, also when you made them yourself: only the API
server talks to etcd, and `kubeadm join` gets the cluster's CA from the cluster. Copy them only
for something on the workers that connects to etcd directly, such as a network plugin or
monitoring. With `kubeadmJoin`, don't write files that `kubeadm join` creates, such as
`/etc/kubernetes/pki/ca.crt`: it refuses a host that has them.

### `playbooks`

Ansible playbooks, run in order. Each is either `inline` YAML or a `configMapRef`
(`name` and `key`) in the operator's namespace. Use `hosts: all` in your plays: the
inventory has only the hosts of the run. Tasks run as root (`become` is on).

The Job uses the image in the Helm value `hostConfigs.image`. A playbook can only use
the collections in it; build your own image from it to add some. Another image for only one
HostConfig goes into [`job.image`](#job).
Next to it are `imagePullPolicy`, `imagePullSecrets` for a private registry, and `resources` for
the Job's CPU and memory.

Write playbooks that can run twice without harm (Ansible calls them idempotent): a retry
or a changed configuration runs all of them again.

### `variables` and `variablesSecretRef`

`variables` is a map of extra variables, stored in plain text. `variablesSecretRef`
(`name` and `key`) selects a Secret in the operator's namespace that holds a YAML or
JSON document of variables, and wins over `variables`. Set `no_log: true` on tasks that
use a secret, or Ansible may print it in the Job's log.

### `kubeadmJoin`

For clusters made with **kubeadm**. For others, there are [`k3sJoin`](#k3sjoin) and [`rke2Join`](#rke2join).

When set (`{}` is enough), each host joins the cluster the operator runs in as a worker,
after the playbooks. See [Joining the cluster](#joining-the-cluster).

| Field | Default | Meaning |
|---|---|---|
| `apiServerEndpoint` | from `kube-public/cluster-info` | `host:port` of the API server the hosts join |
| `installPackages` | `true` | prepare the host and install containerd, kubeadm and kubelet (on [these distributions](#distributions)) |
| `versions` | none | [which versions](#versions) `installPackages` installs |
| `kubernetesPackages` | `pkgs.k8s.io` | [where](#kubernetespackages) `installPackages` gets kubeadm and kubelet from |
| `images` | the registries | [mirrors](#images) for the images that containerd pulls, and the `pause` image |
| `proxy` | none | [HTTP proxy](#proxy) for the downloads of `installPackages` and the images that containerd pulls |
| `labels` | none | labels of the nodes |
| `ignorePreflightErrors` | none | kubeadm preflight checks that only warn |

#### Distributions

`installPackages` supports these:

| Distribution | Tested | containerd | Updates until |
|---|---|---|---|
| Ubuntu | 24.04 | its own, 2.x | 2029 |
| Debian | 13 | its own, 1.7 | 2028, then 2030 with LTS |
| Rocky Linux, AlmaLinux | 9, 10 | Docker's, 2.x | 2032, 2035 |
| Fedora | 44, 45 | its own, 2.x | June 2027, December 2027 |
| openSUSE Leap | 16.1 | its own, 1.7 | November 2028 |

The dates are from [endoflife.date](https://endoflife.date/), as of December 2026. Fedora supports a release for about 13
months. Plan to replace such nodes with a newer release every year, by changing the image of their VM template.

Others of the Red Hat family, such as Red Hat Enterprise Linux and CentOS Stream, use the same tasks but aren't tested. For
everything else, see [Other distributions](../guides/join-hosts.md#other-distributions).

On the Red Hat family, which includes Fedora:

- **containerd** comes from the host's own package sources if they have a package `containerd` or `containerd.io`. Otherwise the
  operator adds Docker's repository, `download.docker.com`, for this one package. To get it from a server of your own, add that
  as a package source to the VM template.
- **Version 10 of Rocky Linux and AlmaLinux needs a newer CPU type** than many VMs have: `x86-64-v3` or `host`. Set it with
  [`vm.cpuType`](vmnodepool.md#cpu-type). AlmaLinux also has images for `x86-64-v2`.
- **Version 10 of Rocky Linux and AlmaLinux may restart once before it joins.** A kernel module that Kubernetes needs is in the package
  `kernel-modules-extra`. When the package sources no longer have it for the running kernel, the operator installs the newest
  kernel and restarts the host.
- **SELinux stays as it is.** containerd doesn't separate containers with it by default.
- **firewalld** blocks the traffic of pods unless you open the [ports of Kubernetes](https://kubernetes.io/docs/reference/networking/ports-and-protocols/)
  and of your network add-on. Do that, or turn it off, in the image or a playbook.

On openSUSE Leap:

- **Use the image whose name has `Minimal-VM` and `Cloud`**, from the
  [appliances of the release](https://download.opensuse.org/distribution/leap/16.1/appliances/). The others don't have cloud-init.
- **The versions of kubeadm, kubelet and the network plugins are locked** (`zypper locks`), so that updates of the host leave them alone.
- **SELinux stays as it is**, as on the Red Hat family.

#### `versions`

By default, a node gets the newest patch of the cluster's minor version, and the newest containerd of
its package sources. Nodes that join months apart then differ by a patch, which Kubernetes supports.
To choose them yourself:

```yaml
kubeadmJoin:
  versions:
    kubernetes: "1.36.4"
    containerd: "2.2.1"
```

- `kubernetes` is the version of kubeadm and kubelet. Its minor version must be the cluster's.
  Otherwise the HostConfig says so (`JoinNotPossible`) and no host joins, so change it when you
  upgrade the cluster to another minor version. `Cluster` always takes the API server's own
  version.
- `containerd` must be a version that the host's package sources still offer. Ubuntu and Debian keep only
  a few, so an exact version can stop working after a while. The run then fails at
  `Install containerd`.
- Only hosts that haven't joined yet get these versions. The VMs of a VMNodePool whose nodes have
  others are [outdated](vmnodepool.md#outdated-vms), and with `disruption.outdated: Replace`, the
  operator [replaces them](vmnodepool.md#replacing-them) one at a time. So with
  `kubernetes: Cluster`, the nodes follow the control plane after you have upgraded it.
- As with every change of a HostConfig, your playbooks run again on all hosts.

##### The newest patch version

```yaml
kubeadmJoin:
  versions:
    kubernetes: Latest
    minAge: 168h
```

With `Latest`, the operator looks for new patch versions by itself, and nodes get the newest one.
It needs the Helm value [`kubernetesVersions.check`](../reference/configuration.md#helm-values),
which is off by default, because the operator then asks `pkgs.k8s.io` once a day. Together with
`disruption.outdated: Replace` of the VMNodePool, existing nodes are moved to a new version too,
one at a time and within the [budgets](vmnodepool.md#disruption).

- **Only patch versions.** The minor version is always the control plane's, which the operator
  never upgrades.
- **`minAge`** is how long the operator must have known a version before nodes get it, in case it
  has a problem. The default is a week, and `0s` takes new versions at once. The list has no
  dates: when the operator looks for the first time, it takes the second newest version, and the
  newest one after `minAge`.
- **Never older than the control plane:** when that has a newer patch version than the chosen one,
  nodes get it without waiting.
- **When it can't look**, nodes keep getting the version they got before. If there is none yet,
  no host joins, and the condition says why (`JoinNotPossible`).

`status.kubernetesVersions` has the version that nodes get, newer ones that wait for `minAge`,
when the operator last looked, and why that failed:

```sh
kubectl get hostconfig workers -o jsonpath='{.status.kubernetesVersions}'
```

#### `kubernetesPackages`

Hosts get kubeadm and kubelet from the Kubernetes project's server, `pkgs.k8s.io`. If they can't reach it, or may only
use your own package server, name another repository with these packages:

```yaml
kubeadmJoin:
  kubernetesPackages:
    url: https://mirror.example.com/kubernetes/{minor}/{type}
    key: |
      -----BEGIN PGP PUBLIC KEY BLOCK-----
      ...
      -----END PGP PUBLIC KEY BLOCK-----
```

- `url` is the directory with the files `Packages` and `InRelease`, or for the Red Hat family and openSUSE, with `repodata`. `{type}` stands for
  `deb` or `rpm`, whichever the host uses. You can leave it out if all hosts use the same. `{minor}` stands for the cluster's minor version, such as
  `v1.36`, so that it stays right after an upgrade. Without `{minor}`, change the URL when you upgrade the
  cluster to another minor version.
- `key` is the public key that the repository is signed with. A mirror that copies `pkgs.k8s.io` unchanged keeps its
  signature, whose key is `https://pkgs.k8s.io/core:/stable:/v1.36/deb/Release.key`. Without `key`, hosts get it from
  `Release.key` in the repository, or for the Red Hat family and openSUSE, from `repodata/repomd.xml.key`. They then trust whoever runs that server, so give the key if you can. With `http://` you must.
- The hosts must trust the server's certificate. For a CA of your own, add it to the image, or with
  [`files`](#files) and a playbook, which both run before the host joins.
- Logins in the URL aren't supported.
- `versions.kubernetes: Latest` still looks for versions on `pkgs.k8s.io`. Raise `minAge` if your mirror gets them later.

To use it for all HostConfigs, set the Helm value
[`hostConfigs.kubernetesPackages`](../reference/configuration.md#helm-values). A HostConfig's own setting replaces it as
a whole. Only hosts that join afterwards use it.

Only the Kubernetes packages come from there. containerd comes from the package sources that the host has, or on the
Red Hat family from [Docker's repository](#distributions).

#### `images`

containerd gets images from the registry in their name. To use your own servers instead:

```yaml
kubeadmJoin:
  images:
    pause: registry.k8s.io/pause:3.10.1
    mirrors:
      - registry: registry.k8s.io
        url: https://mirror.example.com
        ca: |
          -----BEGIN CERTIFICATE-----
          ...
          -----END CERTIFICATE-----
      - registry: docker.io
        url: https://registry.example.com/v2/docker-hub
      - registry: "*"
        url: https://mirror.example.com
```

- `registry` is the registry as in the images' names. `*` is every registry without an entry of its own.
- `url` is a server with these images under the same names. If it has a path, it is the complete address of the registry's API and must
  include `/v2`, as for registries that keep each mirror in a project.
- `ca` is the certificate of the authority that signed the mirror's certificate, if the hosts don't trust it already.
- When a mirror doesn't have an image or doesn't answer, containerd asks the registry itself. To prevent that, block the
  registry in your network.
- `pause` is the image of the container that keeps a pod's network. Without it, containerd uses its own default, which it gets through
  the mirror of `registry.k8s.io`.
- Mirrors that need a login aren't supported.

To use them for all HostConfigs, set the Helm values under [`hostConfigs.images`](../reference/configuration.md#helm-values). A
HostConfig's own `images` replaces them as a whole. Only hosts that join afterwards use them.

Without internet access, hosts also need the Kubernetes packages from [`kubernetesPackages`](#kubernetespackages), and a
mirror for the distribution's own packages, which you set in the VM template. On the Red Hat family, it also needs containerd.

#### `proxy`

For hosts that only reach the internet through an HTTP proxy:

```yaml
kubeadmJoin:
  proxy:
    url: http://proxy.example.com:3128
    noProxy: [registry.example.com, .internal.example.com, 192.0.2.0/24]
    loginSecretRef:
      name: proxy-login
```

- apt, the download of the package key and containerd use it, for `http` and `https`. The settings stay on the host, so that later
  updates and image pulls work too.
- dnf and zypper only use it while the host joins. For later updates, set `proxy` in the image's `/etc/dnf/dnf.conf`, or on
  openSUSE, `/etc/sysconfig/proxy`.
- `noProxy` are names, domains, IP addresses and networks that hosts reach directly. The API server and the host itself always are.
  apt only knows names and IPv4 addresses, so list a package mirror by its name.
- `loginSecretRef` is a Secret in the operator's namespace with the keys `username` and `password`. On the hosts, only
  root can read the files with the login. Don't put a login in `url`; the API refuses it.
- `kubeadm join`, the kubelet and your playbooks don't use the proxy. Neither do pods: they need settings of their own.

To use a proxy for all HostConfigs, set the Helm value [`hostConfigs.proxy`](../reference/configuration.md#helm-values). A
HostConfig's own `proxy` replaces it as a whole. Only hosts that join afterwards use it: joined hosts keep what they have,
also when the login changes.

The operator itself doesn't use this proxy.
### `k3sJoin`

For clusters made with [k3s](https://k3s.io). Each host joins the cluster the operator runs in as an agent, after the
playbooks.

```yaml
spec:
  k3sJoin:
    serverURL: https://k3s.example.com:6443
```

| Field | Default | Meaning |
|---|---|---|
| `serverURL` | required | the address of a k3s server, or of what stands in front of several |
| `version` | the API server's | the version of k3s, such as `1.36.8+k3s1`, or `Cluster` |
| `downloadURL` | the releases of k3s on GitHub | where hosts download k3s from |
| `images` | the registries | [mirrors](#images) for the images, and the `pause` image |
| `proxy` | none | [HTTP proxy](#proxy) for the download and the images |
| `labels` | none | labels of the nodes |

**For each run, the operator** creates a bootstrap token that expires and is deleted when the run ends, as with
kubeadm. It gives the hosts the token together with the hash of the cluster's CA, so they join no other cluster. Nobody
has to copy the server's own token, which never expires. A host that has
`/var/lib/rancher/k3s/agent/client-kubelet.crt` already joined and is left alone. Nodes that joined don't need the token
again, also not after a restart.

**On the host**, it downloads the one file `k3s`, checks it with the SHA-256 sums of the same release, and writes
`/etc/rancher/k3s/config.yaml` and the service `k3s-agent`, like k3s' own installer. k3s has containerd and the network
plugin built in. Swap stays as it is.

- **`version`:** the minor version must be the cluster's. With `version` set, nodes with another one are outdated, and a
  VMNodePool can [replace them](vmnodepool.md#outdated-vms). `Cluster` follows the cluster: update the servers, and the
  nodes follow.
- **`downloadURL`:** a server of your own needs `v1.36.8+k3s1/k3s` and `v1.36.8+k3s1/sha256sum-amd64.txt` below that URL; for arm64
  `k3s-arm64` and `sha256sum-arm64.txt`. Without one, put `k3s` into the VM template as `/usr/local/bin/k3s`: a host that has the
  right version downloads nothing.
- **Mirrors:** if a mirror doesn't have an image or doesn't answer, k3s asks the registry itself.
- **Distributions:** tested with Ubuntu 24.04, Debian 13, Rocky Linux 9 and 10, Fedora 45 and openSUSE Leap 16.1.
- **SELinux stays as it is.** Hosts that use it also get the package `k3s-selinux`, which tells SELinux what k3s may do, and
  `container-selinux` from the distribution. The first one comes from `rpm.rancher.io`, k3s' own package source, and hosts check its signature. A host that
  has the policy already asks nobody: if your hosts can't reach that server, install both packages in the VM template. By default, k3s
  doesn't separate containers with SELinux.
- **Version 10 of Rocky Linux and AlmaLinux** needs a [newer CPU type](#distributions) here too, and may restart once before it joins.

These connections must be open:

| From | To | Port |
|---|---|---|
| the hosts | the k3s servers | TCP 6443 |
| all nodes | all nodes | UDP 8472, for the network plugin that k3s brings (VXLAN) |
| all nodes | all nodes | TCP 10250, for logs, `kubectl exec` and metrics |

The rest of [Joining the cluster](#joining-the-cluster) about labels, taints and waiting for the nodes holds for k3s too.

### `rke2Join`

For clusters made with [RKE2](https://docs.rke2.io). It has the same fields as [`k3sJoin`](#k3sjoin) and works the same way,
because RKE2 contains k3s:

```yaml
spec:
  rke2Join:
    serverURL: https://rke2.example.com:9345
```

What differs:

- **`serverURL` has port 9345,** where nodes register, not the API server's 6443. The hosts need both ports.
- **`version`** looks like `1.36.8+rke2r1`.
- **`downloadURL`:** hosts get `rke2.linux-amd64.tar.gz` and its SHA-256 sums from the releases of RKE2 on GitHub, or from below
  that URL. They unpack it in `/usr/local`, as RKE2's own installer does.
- **Images:** RKE2 pulls more and larger ones than k3s when a node joins, by default from Docker Hub. Without a
  [mirror](#images), many new nodes can reach its rate limit.
- **Files on the host** are in `/etc/rancher/rke2` and `/var/lib/rancher/rke2`, and the service is `rke2-agent`.
- **SELinux:** the package is `rke2-selinux`.
- **Ports between nodes** depend on your network plugin; see [RKE2's list](https://docs.rke2.io/install/requirements).
- **Tested** with the same distributions as k3s, and with RKE2's default network plugin only.

### `job`

`job.image` is the Ansible image for this HostConfig, instead of the Helm value
`hostConfigs.image`. Use it for an exception, such as collections that only a few hosts need, or
an older Ansible for old hosts:

```yaml
job:
  image: registry.example.com/ansible/network:1.4.0
```

- **It must be allowed.** The Helm value `hostConfigs.allowedImages` lists the images that
  HostConfigs may choose. By default there are none, and the HostConfig says `ImageNotAllowed`.
- **It needs** `ansible-playbook`, an OpenSSH client and a POSIX shell, like the default image.
- **The pull policy, pull secrets, CPU and memory** in the Helm values apply to it too.
- **Another image doesn't configure hosts again.** Hosts that are new, changed or failed get it
  with their next run. To use it for all, [run it again](#how-a-run-works).

### `rollout`

By default, a change runs on all hosts at once, up to 40 in a run. A playbook that restarts containerd or the network
then disturbs every node at the same time, and a mistake reaches all of them. With `rollout`, a change goes
to a few hosts at a time:

```yaml
spec:
  rollout:
    maxUnavailable: "1"   # or a percentage of the hosts, such as "25%"
    drain: true           # move the pods away first; the default is false
```

`maxUnavailable` is a number, or a percentage that is rounded up. The default is `1`.

- **The next hosts wait until the last ones are back.** With `kubeadmJoin`, that means until their nodes are Ready,
  and at least a minute after the run, because Kubernetes takes most of a minute to notice a kubelet that stopped. The
  operator doesn't know the nodes of other HostConfigs, so there it only waits for the run.
- **Hosts that are down count too:** a host whose VM or node isn't Ready takes one of the places. If it can be
  configured, it goes first.
- **A failed host stops the rollout.** The others keep their earlier configuration, and only the failed
  host is tried again. After you change the HostConfig once more, the failed hosts get that first, and the others follow when
  it worked. If you take the change back, the hosts it never reached need no run.
- **New hosts don't wait.** They join with a run of their own, also while a rollout is stopped.
- **Pods stay on a node** while Ansible works on it, unless you set [`drain`](#moving-the-pods-away-first).

To see how far it is:

```bash
kubectl get hostconfig workers -o jsonpath='{range .status.hosts[*]}{.name}{"\t"}{.state}{"\t"}{.message}{"\n"}{end}'
```

Changing `rollout` doesn't configure hosts again.

#### Moving the pods away first

With `drain: true`, the operator empties a node before a changed configuration goes to its host. Use it when your
playbooks restart containerd, the network or the machine. It needs `kubeadmJoin`, `k3sJoin` or `rke2Join`.

1. It cordons the node and evicts its pods. PodDisruptionBudgets are respected. Pods of DaemonSets stay, and so does the
   operator's own pod. A pod that tolerates cordoned nodes and comes back at once stays as well.
2. The run starts when the pods of all hosts of this step are gone. After the Helm value `drainTimeout`, 10
   minutes by default, it starts with those that are left.
3. When the node has been Ready for a minute after the run, pods can go to it again, and the next host follows.

- **Make sure that the other nodes have room.** The operator doesn't check it. With
  [`scaling.pendingPods`](vmnodepool.md#scaling-for-pending-pods), evicted pods that find no place can make the pool add a VM.
- **A node whose run failed stays cordoned** until a run succeeds, so that nothing starts on a node that is half configured.
- **A node that was cordoned before stays cordoned** afterwards.
- **Hosts are left out** while their node, or a pod on it, has the annotation `pvekit.dev/do-not-disrupt: "true"`. They keep
  their earlier configuration until it's gone.
- **If you change your mind:** when you take the change back, turn `drain` off or delete the HostConfig, the node takes pods
  again. With the annotation `pvekit.dev/paused`, everything stays as it is.
- **New hosts aren't drained,** and neither are nodes that aren't Ready.

The node has the annotation `pvekit.dev/drained-for` meanwhile. The Helm value `drainNodes` must be `true`, as it is by default.

### `timeout`

Default `30m`. The limit for one run, including its retries.

A run configures up to 40 hosts, 20 at a time. More hosts wait for the next run. Ansible
finishes each task on all of them before it starts the next, so one slow host holds up the
others. When a run reaches the limit, all its hosts count as failed and are tried again after 10
minutes; raise `timeout` if your playbooks take long on many hosts.

Hosts that are new don't wait for a run that is going on: they get one of their own, up to three at the same
time, in `status.currentRun` and `status.moreRuns`. Changes to hosts that were configured before, and new tries
after a failure, wait until no run is going on; while such a host waits, new ones wait with it, so that changes
get their turn. If you upgraded the operator without
[applying the chart's CRDs](../operations.md#upgrades), new hosts wait too, and the operator's log says so.

## How a run works

```mermaid
sequenceDiagram
  participant You
  participant Op as Operator
  participant Job as Job (Ansible)
  participant Host
  You->>Op: create a HostConfig
  Op->>Op: find hosts that are new or out of date
  Op->>Job: create the Job, its files and a bootstrap token
  Job->>Host: SSH: playbooks, then kubeadm join
  Job-->>Op: result of each host
  Op->>Op: delete the token and files, update the status
  Host-->>Op: the node becomes Ready
```

1. The operator works out a hash of the files, playbooks, variables and `kubeadmJoin`. A host is
   `Pending` when it's new, or it was last configured with another hash. A host listed in
   `hosts` is also `Pending` when its address changes, since it may be another machine.
   The hash is keyed with the Secret `proxmox-operator-hash-key`, which the operator creates in
   its namespace, so nobody can test guesses of your Secrets against it. Without that Secret,
   the operator makes a new key and configures every host once more.
2. It creates a Job named `hostconfig-<name>-<number>` for the pending hosts, up to 40 at a
   time. New hosts don't wait for a Job that runs already: they get one of their own, up to three
   at once. The other hosts wait, [as described above](#timeout).
3. The Job waits up to five minutes for each host's SSH, copies the files, runs the playbooks and then the
   join. Each download of the join is tried three times, and the whole Job is retried twice when a host
   fails, so a network outage of about a minute does no harm. The Job avoids running on the nodes it
   configures when there are others. It uses the operator's
   [`nodeSelector` and `tolerations`](../reference/configuration.md#running-on-the-control-plane).
4. The operator records each host's result. A failed host doesn't hold back the others, unless there is
   a [`rollout`](#rollout), and is tried again ten minutes later.

A change to the spec, or to a Secret or ConfigMap it uses for files, playbooks or variables, configures
every host again, all at once or [in steps](#rollout). Changes in ConfigMaps and Secrets are noticed within the operator's
`resyncPeriod`. Changing only `ssh`, `job`, `rollout` or `timeout` doesn't start a run.

To run again without a change:

```bash
kubectl annotate hostconfig workers pvekit.dev/rerun="$(date +%s)" --overwrite
```

## Joining the cluster

With `kubeadmJoin`, for each run the operator:

1. reads the API server's address and CA from the ConfigMap `kube-public/cluster-info`,
   which kubeadm creates. The hosts must reach that address;
2. creates a bootstrap token in `kube-system`, valid for `timeout` plus five minutes, and
   deletes it when the run ends;
3. with `installPackages`, turns swap off for good (in `/etc/fstab`, and systemd's `swap.target`), loads the kernel modules, sets the sysctls,
   and installs containerd and the cluster's minor version of kubeadm and kubelet from
   `pkgs.k8s.io` or [your mirror](#kubernetespackages);
4. runs `kubeadm join`, pinning the cluster's CA. A host that has
   `/etc/kubernetes/kubelet.conf` and the certificate it names already joined and doesn't join
   again. What a join left that was cut off, for example by an outage of the control plane, is
   deleted before the next one;
5. lets the kubelet use `/etc/resolv.conf` if the DNS file that the cluster's kubelet configuration
   names doesn't exist on the host. This is so when the control plane runs `systemd-resolved` and the
   host doesn't;
6. waits for the Kubernetes node with the host's name to be Ready.

The nodes get `labels`. With `vmNodePoolRef` they also get the pool's
`kubernetes.labels` and `kubernetes.taints`, and the
[labels of the operator](vmnodepool.md#kubernetes), such as `pvekit.dev/vmnodepool=<pool>`.
Your labels and taints are only applied when a host joins: later changes don't reach nodes
that already joined.

The control plane must be managed by kubeadm, and a network plugin (CNI) must run on new
nodes, or they never become Ready. Kubernetes doesn't let a kubelet set labels under
`kubernetes.io` or `k8s.io` on itself, except a few; `kubeadm join` fails with others.

## Status

```yaml
status:
  summary: 1/2
  runs: 2
  hosts:
    - name: worker-1
      address: 192.0.2.21
      state: Configured
      configHash: 5f1c0a9e33b2
      lastRunTime: "2026-10-09T15:04:05Z"
      nodeReady: true
    - name: worker-2
      address: 192.0.2.22
      state: Failed
      configHash: 5f1c0a9e33b2
      lastRunTime: "2026-10-09T15:04:05Z"
      message: "couldn't connect over SSH; see: kubectl -n proxmox-operator logs job/hostconfig-workers-2"
```

| State | Meaning |
|---|---|
| `Pending` | waits for a run; with a [`rollout`](#rollout), the message says what for |
| `Running` | in the current run |
| `Configured` | the last run succeeded with the current configuration |
| `Failed` | the last run failed; tried again after ten minutes |

### Conditions

| Type | Status | Reason | Meaning |
|---|---|---|---|
| `Ready` | True | `Ready` | every host is configured and, with `kubeadmJoin`, its node is Ready |
| `Ready` | False | `Running` | a Job is running; the message names it, and says why its pod hasn't started if it hasn't |
| `Ready` | False | `HostFailed` | a host failed; the message names the task it failed on and the command that shows the log |
| `Ready` | False | `WaitingForHosts` | the VMNodePool has no Ready VM yet |
| `Ready` | False | `RollingOut` | hosts wait to get a change, because of [`rollout`](#rollout) |
| `Ready` | False | `NodesNotReady` | hosts joined but their nodes aren't Ready |
| `Ready` | False | `VMNodePoolNotFound`, `SecretNotFound`, `ConfigMapNotFound` | something the HostConfig names doesn't exist |
| `Ready` | False | `SecretNotAllowed` | it names a Secret that the operator itself runs with, such as the Proxmox token |
| `Ready` | False | `ImageNotAllowed` | the Helm value `hostConfigs.allowedImages` doesn't have its `job.image` |
| `Ready` | False | `JoinNotPossible` | the cluster has no usable `kube-public/cluster-info`, a label or taint isn't valid, or `versions.kubernetes` can't be used |
| `Ready` | False | `Paused` | it is [paused](../operations.md#pausing); the rest of the message says how it is otherwise |
| `Ready` | Unknown | `RunError` | a Kubernetes API call failed; retried with backoff |

Events: `RunStarted`, `RunSucceeded` and `RunFailed`, and `KubernetesVersionChosen` when `Latest` stands for another
version.

## Validation

The API server rejects a HostConfig when:

- its name isn't a DNS label of at most 40 characters;
- it sets both or neither of `hosts` and `vmNodePoolRef`;
- it sets none of `files`, `playbooks`, `kubeadmJoin`, `k3sJoin` and `rke2Join`, or more than one of the last three;
- a file's path isn't absolute, or it sets both or neither of `secretRef` and `configMapRef`;
- a playbook sets both or neither of `inline` and `configMapRef`;
- a host's name isn't a DNS label, or its address isn't an IP address or DNS name;
- `rollout.maxUnavailable` isn't a number from 1, or a percentage from `1%` to `100%`.

## Deleting a HostConfig

Deleting a HostConfig stops a run in progress and deletes its Jobs. It undoes nothing:
the hosts keep their configuration, and nodes stay in the cluster. To remove a node, see
[Remove a joined host](../guides/join-hosts.md#remove-a-joined-host).

When a VMNodePool deletes a VM that joined, it drains its Kubernetes node first and deletes
the Node afterwards. See
[How a VM is created and deleted](vmnodepool.md#how-a-vm-is-created-and-deleted).

## Security

Anyone who can create HostConfigs can run commands as root on the hosts, and can use any
Secret in the operator's namespace. Treat that permission as administrator access. See
[Security → HostConfig](../security.md#hostconfig).
