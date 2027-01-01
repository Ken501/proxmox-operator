#!/usr/bin/env bash
# End-to-end test of HostConfig, without Proxmox: a kind cluster runs the operator, and
# an Ubuntu container with systemd and SSH stands in for a VM. The operator must install
# containerd and kubeadm on it over SSH, join it to the cluster and see its node Ready.
#
# Needs docker, kind, helm and ssh-keygen. KEEP=1 leaves the cluster for inspection.
set -euo pipefail
cd "$(dirname "$0")/../.."

CLUSTER=pvekit-e2e
NODE_IMAGE=${NODE_IMAGE:-mirror.gcr.io/kindest/node:v1.36.1}
ANSIBLE_IMAGE=${ANSIBLE_IMAGE:-mirror.gcr.io/alpine/ansible:2.22.1}
# The distribution of the host, for example mirror.gcr.io/library/debian:trixie or
# mirror.gcr.io/rockylinux/rockylinux:10
HOST_BASE=${HOST_BASE:-mirror.gcr.io/library/ubuntu:24.04}
IMAGE=proxmox-operator:e2e
HOST=e2e-host
NS=proxmox-operator
CP=$CLUSTER-control-plane

# kubectl from inside the control plane, so the script needs no route to the API server.
k() { docker exec -i "$CP" kubectl --kubeconfig /etc/kubernetes/admin.conf "$@"; }
# load <container> <archive>: import images. Through a file: archives piped into docker
# exec arrived damaged now and then.
load() {
  docker cp -q "$2" "$1:/root/images.tar"
  docker exec "$1" ctr -n k8s.io images import /root/images.tar
  docker exec "$1" rm /root/images.tar
}
step() { printf '\n==> %s\n' "$*"; }
# The distributions' package servers fail now and then. The last try shows all that it does
build() {
  for wait in 10 30; do
    docker build -q "$@" && return
    echo "docker build failed; trying again in $wait seconds"
    sleep $wait
  done
  docker build --progress plain "$@"
}

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    step "Failed; state for debugging"
    k get hostconfigs,nodes -o wide || true
    k get hostconfig e2e -o yaml || true
    k -n $NS get all || true
    k -n $NS logs deploy/proxmox-operator --tail=50 || true
    k -n $NS logs -l pvekit.dev/hostconfig --tail=200 --prefix || true
    docker exec $HOST journalctl -u kubelet --no-pager -n 40 || true
    docker top $HOST || true
    docker exec $HOST sh -c 'tail -n 30 /var/log/dnf5.log /var/log/dnf.log /var/log/apt/term.log /var/log/zypper.log 2>/dev/null' || true
  fi
  if [ -z "${KEEP:-}" ]; then
    docker rm -fv $HOST >/dev/null 2>&1 || true
    kind delete cluster --name $CLUSTER || true
    rm -rf "$work"
  fi
  exit "$status"
}
work=$(mktemp -d)
trap cleanup EXIT

step "Build the images"
build -t $IMAGE .
build --build-arg BASE="$HOST_BASE" -t $HOST:e2e test/kind

step "Create the cluster"
kind create cluster --name $CLUSTER --image "$NODE_IMAGE" --kubeconfig "$work/kubeconfig" --wait 120s
# As in a real cluster, where only the control plane exists before the first worker
k taint node $CP node-role.kubernetes.io/control-plane:NoSchedule
# As with a control plane on Ubuntu. The host has no systemd-resolved, so not this file either.
k -n kube-system get configmap kubelet-config -o yaml \
  | sed 's#^    kind: KubeletConfiguration$#&\n    resolvConf: /run/systemd/resolve/resolv.conf#' | k replace -f -
docker pull -q "$ANSIBLE_IMAGE"
for image in $IMAGE "$ANSIBLE_IMAGE"; do
  docker save -o "$work/images.tar" "$image"
  load $CP "$work/images.tar"
done

step "Start the host"
docker run -d --name $HOST --hostname $HOST --network kind --privileged --cgroupns=private \
  --tmpfs /run --tmpfs /tmp -v /var -v /lib/modules:/lib/modules:ro $HOST:e2e
ssh-keygen -q -t ed25519 -N '' -f "$work/id"
docker exec -i $HOST sh -c 'install -d -m 700 -o ubuntu -g ubuntu /home/ubuntu/.ssh && cat > /home/ubuntu/.ssh/authorized_keys && chown ubuntu:ubuntu /home/ubuntu/.ssh/authorized_keys' < "$work/id.pub"
# What a join leaves that the control plane was away for: the kubelet has written this file, but never got
# the certificate. Such a host hasn't joined
docker exec -i $HOST sh -c 'mkdir -p /etc/kubernetes/pki && echo old > /etc/kubernetes/pki/ca.crt && cat > /etc/kubernetes/kubelet.conf' <<YAML
apiVersion: v1
kind: Config
users:
- name: default-auth
  user:
    client-certificate: /var/lib/kubelet/pki/kubelet-client-current.pem
    client-key: /var/lib/kubelet/pki/kubelet-client-current.pem
YAML
address=$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' $HOST)

cp=$(docker inspect -f '{{.NetworkSettings.Networks.kind.IPAddress}}' $CP)

step "Install the operator"
k create namespace $NS
k label namespace $NS pod-security.kubernetes.io/enforce=restricted
# Proxmox isn't reachable here; the operator logs that and carries on.
k -n $NS create secret generic proxmox --from-literal=tokenID=e2e@pve\!e2e --from-literal=tokenSecret=none
helm template proxmox-operator charts/proxmox-operator --namespace $NS --include-crds \
  --set proxmox.url=https://pve.example.com:8006 --set proxmox.existingSecret=proxmox \
  --set image.repository=proxmox-operator --set image.tag=e2e --set hostConfigs.image="$ANSIBLE_IMAGE" \
  --set 'nodeSelector.node-role\.kubernetes\.io/control-plane=' \
  --set networkPolicy.enabled=true --set "networkPolicy.kubernetesCIDRs={$cp/32}" \
  --set 'networkPolicy.proxmoxCIDRs={192.0.2.1/32}' --set "networkPolicy.hostCIDRs={$address/32}" \
  | k apply --server-side -f -
k -n $NS rollout status deploy/proxmox-operator --timeout=120s

step "Check that the NetworkPolicies let through what they should, and nothing else"
# reach <expected: open|blocked> <label> <address> <port>: connect from a pod with that label
reach() {
  k -n $NS delete pod probe --ignore-not-found --force --grace-period=0 2>/dev/null
  k apply -f - <<YAML
apiVersion: v1
kind: Pod
metadata: {name: probe, namespace: $NS, labels: {$2}}
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  tolerations: [{operator: Exists}]
  securityContext: {runAsNonRoot: true, runAsUser: 65532, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: probe
      image: $ANSIBLE_IMAGE
      # The network plugin needs a moment to know a new pod.
      command: ["python3", "-c", "import socket,time; time.sleep(5); socket.create_connection((\"$3\", $4), 5)"]
      securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
YAML
  for _ in $(seq 60); do
    phase=$(k -n $NS get pod probe -o jsonpath='{.status.phase}')
    case $phase in Succeeded | Failed) break ;; esac
    sleep 1
  done
  case $phase in
    Succeeded) got=open ;;
    Failed) got=$(k -n $NS logs probe | grep -q "timed out\|refused\|unreachable" && echo blocked || echo broken) ;;
    *) got=$phase ;;
  esac
  echo "$2 to $3:$4: $got, want $1"
  [ "$got" = "$1" ]
}
operator="app.kubernetes.io/name: proxmox-operator, app.kubernetes.io/instance: proxmox-operator"
job="pvekit.dev/hostconfig: probe"
# Without a policy both are open, so a blocked one is the policy's doing.
reach open "e2e: none" "$cp" 6443
reach open "e2e: none" "$address" 22
reach open "$operator" "$cp" 6443
reach blocked "$operator" "$address" 22
reach open "$job" "$address" 22
reach blocked "$job" "$cp" 6443
k -n $NS delete pod probe --force --grace-period=0

step "Create the HostConfig"
k -n $NS create secret generic e2e-ssh --type=kubernetes.io/ssh-auth --from-file=ssh-privatekey=/dev/stdin < "$work/id"
sed "s/HOST_ADDRESS/$address/" test/kind/hostconfig.yaml | k apply -f -

# The cluster's own images, so that the new node pulls nothing from Docker Hub.
step "Wait for containerd on the host, then copy the cluster's network images"
installed=
for _ in $(seq 450); do # the package servers can be slow
  # Written after the join playbook's last restart of containerd
  docker exec $HOST grep -rqs pkgs.k8s.io /etc/apt/sources.list.d /etc/yum.repos.d /etc/zypp/repos.d && installed=1 && break
  sleep 2
done
[ -n "$installed" ] || { echo "containerd wasn't installed within 15 minutes" >&2; exit 1; }
images=$(docker exec $CP crictl images -o json | grep -oE '"[^"]*(kindnetd|kube-proxy|/pause):[^"]+"' | tr -d '"')
# shellcheck disable=SC2086 # one argument per image
docker exec $CP ctr -n k8s.io images export --platform "linux/$(docker version -f '{{.Server.Arch}}')" /root/images.tar $images
docker cp -q $CP:/root/images.tar "$work/images.tar"
# openSUSE has ctr in a package of its own and under another name; only this test needs it
docker exec -e ZYPP_LOCK_TIMEOUT=300 $HOST sh -c 'command -v ctr ||
  { zypper -n install containerd-ctr && ln -s containerd-ctr /usr/sbin/ctr; }' >/dev/null
load $HOST "$work/images.tar"

step "Wait for the HostConfig to be Ready"
k wait hostconfig/e2e --for=condition=Ready --timeout=900s
k get hostconfigs,nodes -o wide

step "Kill the active replica, and wait for the other one to take over"
holder() { k -n $NS get lease proxmox-operator.pvekit.dev -o jsonpath='{.spec.holderIdentity}'; }
was=$(holder)
k -n $NS delete pod "${was%%_*}" --force --grace-period=0
for _ in $(seq 60); do
  now=$(holder)
  [ -n "$now" ] && [ "$now" != "$was" ] && break
  sleep 1
done
[ -n "$now" ] && [ "$now" != "$was" ]
echo "$now took over from $was"
k -n $NS rollout status deploy/proxmox-operator --timeout=120s

step "Check the results"
[ "$(k get node $HOST -o jsonpath='{.metadata.labels.e2e}')" = joined ]
[ "$(docker exec $HOST cat /etc/pvekit-e2e)" = "hello from a Secret" ]
[ -z "$(k -n kube-system get secrets --field-selector type=bootstrap.kubernetes.io/token -l pvekit.dev/hostconfig -o name)" ]
docker exec $HOST test ! -e /etc/kubernetes/pvekit-join.json
docker exec $HOST test ! -e /etc/kubernetes/pvekit-joining
[ "$(docker exec $HOST systemctl is-enabled swap.target)" = masked ]
docker exec $HOST grep -q '^resolvConf: /run/systemd/resolve/resolv.conf$' /var/lib/kubelet/config.yaml
docker exec $HOST test ! -e /run/systemd/resolve/resolv.conf
[ "$(docker exec $HOST grep -o -- '--resolv-conf=[^ "]*' /var/lib/kubelet/kubeadm-flags.env)" = --resolv-conf=/etc/resolv.conf ]

step "Start a pod on the host"
# With the pod network, which the operator's own pods don't show: they don't run there
k run e2e-pod --image="$ANSIBLE_IMAGE" --image-pull-policy=IfNotPresent --overrides='{"spec":{"nodeName":"'$HOST'"}}' --command -- sleep 600
k wait pod/e2e-pod --for=condition=Ready --timeout=180s

step "Run it again: the pod must leave first, and a joined host must be left alone"
k patch hostconfig e2e --type=merge -p '{"spec":{"rollout":{"drain":true}}}'
k annotate hostconfig e2e pvekit.dev/rerun=again
k wait hostconfig/e2e --for=jsonpath='{.status.runs}'=2 --timeout=120s
[ -z "$(k get pod e2e-pod --ignore-not-found -o name)" ]
[ "$(k get node $HOST -o jsonpath='{.spec.unschedulable}')" = true ]
k wait hostconfig/e2e --for=condition=Ready --timeout=300s
[ -z "$(k get node $HOST -o jsonpath='{.spec.unschedulable}')" ]
# The Job must not run on the node it configures
[ "$(k -n $NS get pods -l batch.kubernetes.io/job-name=hostconfig-e2e-2 -o jsonpath='{.items[0].spec.nodeName}')" = $CP ]

step "Create the HostConfig again; it runs a Job of its own"
job=hostconfig-e2e-1
was=$(k -n $NS get job $job -o jsonpath='{.metadata.uid}')
# Its Job stays, as when the garbage collector is slow.
k delete hostconfig/e2e --cascade=orphan
sed "s/HOST_ADDRESS/$address/" test/kind/hostconfig.yaml | k apply -f -
k wait hostconfig/e2e --for=condition=Ready --timeout=600s
[ "$(k -n $NS get job $job -o jsonpath='{.metadata.uid}')" != "$was" ]

step "Passed"
