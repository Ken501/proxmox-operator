# A machine as a cloud image would give: Ubuntu, or Debian as BASE, with systemd, SSH and a sudo user, and
# nothing of Kubernetes.
ARG BASE=mirror.gcr.io/library/ubuntu:24.04
FROM $BASE
RUN (id ubuntu || useradd -m -s /bin/bash ubuntu) && apt-get update && \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      dbus iproute2 iptables kmod openssh-server python3 sudo systemd systemd-sysv && \
    rm -rf /var/lib/apt/lists/* && \
    systemctl enable ssh && \
    echo 'ubuntu ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/ubuntu
# A source left behind that doesn't work must not stop the operator
RUN echo 'deb http://127.0.0.1:9/ /' > /etc/apt/sources.list.d/kubernetes.list
# Swap belongs to the machine that runs the test, not to this container
RUN ln -sf /bin/true /usr/sbin/swapoff
STOPSIGNAL SIGRTMIN+3
ENTRYPOINT ["/sbin/init"]
