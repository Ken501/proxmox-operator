#!/usr/bin/env bash
# End-to-end test of joining k3s clusters, without Proxmox: a k3s server in a container runs the
# operator, and a container with systemd and SSH stands in for a VM. The operator must install
# k3s on it over SSH, join it to the cluster and see its node Ready.
#
# Needs docker, helm and ssh-keygen. KEEP=1 leaves the containers for inspection.
set -euo pipefail
cd "$(dirname "$0")/../.."

NAME=pvekit-e2e-k3s
K3S_IMAGE=${K3S_IMAGE:-mirror.gcr.io/rancher/k3s:v1.36.8-k3s1}
ANSIBLE_IMAGE=${ANSIBLE_IMAGE:-mirror.gcr.io/alpine/ansible:2.22.1}
HOST_BASE=${HOST_BASE:-mirror.gcr.io/library/ubuntu:24.04}
SERVER=$NAME-server
HOST=e2e-k3s-host
NS=proxmox-operator

k() { docker exec -i "$SERVER" kubectl "$@"; }
step() { printf '\n==> %s\n' "$*"; }

cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    step "Failed; state for debugging"
    k get hostconfigs,nodes -o wide || true
    k get hostconfig e2e -o yaml || true
    k -n $NS logs deploy/proxmox-operator --tail=50 || true
    k -n $NS logs -l pvekit.dev/hostconfig --tail=200 --prefix || true
    docker exec $HOST journalctl -u k3s-agent --no-pager -n 40 || true
  fi
  if [ -z "${KEEP:-}" ]; then
    docker rm -fv $HOST $SERVER >/dev/null 2>&1 || true
    docker network rm $NAME >/dev/null 2>&1 || true
    rm -rf "$work"
  fi
  exit "$status"
}
work=$(mktemp -d)
trap cleanup EXIT

step "Build the images"
docker build -q -t proxmox-operator:e2e .
docker build -q --build-arg BASE="$HOST_BASE" -t $HOST:e2e test/kind

step "Start the k3s server"
docker network create $NAME
docker run -d --name $SERVER --hostname server --network $NAME --privileged --tmpfs /run --tmpfs /var/run \
  -v /var/lib/rancher/k3s "$K3S_IMAGE" server --disable traefik,metrics-server --tls-san $SERVER
for _ in $(seq 60); do
  k get node server 2>/dev/null | grep -qw Ready && break
  sleep 2
done
k taint node server node-role.kubernetes.io/control-plane:NoSchedule
docker pull -q "$ANSIBLE_IMAGE"
for image in proxmox-operator:e2e "$ANSIBLE_IMAGE"; do
  docker save -o "$work/images.tar" "$image"
  docker cp -q "$work/images.tar" $SERVER:/images.tar
  docker exec $SERVER ctr -n k8s.io images import /images.tar
done

step "Start the host"
docker run -d --name $HOST --hostname $HOST --network $NAME --privileged --cgroupns=private \
  --tmpfs /run --tmpfs /tmp -v /var -v /lib/modules:/lib/modules:ro $HOST:e2e
# Cloud images have them
docker exec $HOST sh -c 'command -v apt-get >/dev/null || exit 0; apt-get -qq update && apt-get -qq install -y ca-certificates >/dev/null'
ssh-keygen -q -t ed25519 -N '' -f "$work/id"
docker exec -i $HOST sh -c 'install -d -m 700 -o ubuntu -g ubuntu /home/ubuntu/.ssh && cat > /home/ubuntu/.ssh/authorized_keys && chown ubuntu:ubuntu /home/ubuntu/.ssh/authorized_keys' < "$work/id.pub"
address=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' $HOST)
server=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' $SERVER)

step "Install the operator"
k create namespace $NS
k label namespace $NS pod-security.kubernetes.io/enforce=restricted
k -n $NS create secret generic proxmox --from-literal=tokenID=e2e@pve\!e2e --from-literal=tokenSecret=none
helm template proxmox-operator charts/proxmox-operator --namespace $NS --include-crds \
  --set proxmox.url=https://pve.example.com:8006 --set proxmox.existingSecret=proxmox \
  --set image.repository=proxmox-operator --set image.tag=e2e --set hostConfigs.image="$ANSIBLE_IMAGE" \
  --set-string 'nodeSelector.node-role\.kubernetes\.io/control-plane=true' |
  k apply --server-side -f -
k -n $NS rollout status deploy/proxmox-operator --timeout=120s
k -n $NS create secret generic e2e-ssh --type=kubernetes.io/ssh-auth --from-file=ssh-privatekey=/dev/stdin < "$work/id"

step "Join the host"
hostconfig() {
  k apply -f - <<YAML
apiVersion: pvekit.dev/v1alpha1
kind: HostConfig
metadata: {name: e2e}
spec:
  hosts: [{name: $HOST, address: $address}]
  ssh: {user: ubuntu, privateKeySecretRef: {name: e2e-ssh}}
  k3sJoin:
    serverURL: https://$1:6443
    labels: {e2e: joined}
    images:
      mirrors: [{registry: docker.io, url: "https://mirror.gcr.io"}]
YAML
}
hostconfig "$server"
k wait hostconfig/e2e --for=condition=Ready --timeout=300s
k get hostconfigs,nodes -o wide

step "Check the results"
version=$(k get node server -o jsonpath='{.status.nodeInfo.kubeletVersion}')
[ "$(k get node $HOST -o jsonpath='{.status.nodeInfo.kubeletVersion}')" = "$version" ]
[ "$(k get node $HOST -o jsonpath='{.metadata.labels.e2e}')" = joined ]
[ -z "$(k -n kube-system get secrets --field-selector type=bootstrap.kubernetes.io/token -l pvekit.dev/hostconfig -o name)" ]
[ "$(docker exec $HOST stat -c '%U %a' /etc/rancher/k3s/config.yaml)" = "root 600" ]

step "Start a pod on the host, with an image from the mirror"
k run e2e-pod --image=busybox:1.37 --overrides='{"spec":{"nodeName":"'$HOST'"}}' --command -- sleep 600
k wait pod/e2e-pod --for=condition=Ready --timeout=180s
k delete pod e2e-pod --now --wait=false

step "Restart the host: it must come back, although its token is gone"
lease() { k -n kube-node-lease get lease $HOST -o jsonpath='{.spec.renewTime}'; }
docker restart $HOST >/dev/null
sleep 20
was=$(lease)
for _ in $(seq 60); do
  now=$(lease)
  [ "$now" != "$was" ] && break
  sleep 2
done
[ "$now" != "$was" ]
k wait node/$HOST --for=condition=Ready --timeout=60s

step "Run it again: a joined host must be left alone"
runs=$(k get hostconfig e2e -o jsonpath='{.status.runs}')
k annotate hostconfig e2e pvekit.dev/rerun=again
k wait hostconfig/e2e --for=jsonpath='{.status.runs}'=$((runs + 1)) --timeout=60s
k wait hostconfig/e2e --for=condition=Ready --timeout=300s

step "Passed"
