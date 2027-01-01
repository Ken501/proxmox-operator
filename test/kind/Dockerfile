# A machine as a cloud image would give: Ubuntu, or another distribution as BASE, with systemd, SSH and a
# sudo user, and nothing of Kubernetes.
ARG BASE=mirror.gcr.io/library/ubuntu:24.04
FROM $BASE
RUN id ubuntu || useradd -m -s /bin/bash ubuntu
# The source left behind doesn't work, which must not stop the operator. Rocky Linux's list of mirrors
# is down now and then, when its main server still works
RUN if command -v apt-get; then \
      apt-get update && \
      DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
        dbus iproute2 iptables kmod openssh-server python3 sudo systemd systemd-sysv && \
      rm -rf /var/lib/apt/lists/* && \
      systemctl enable ssh && \
      echo 'deb http://127.0.0.1:9/ /' > /etc/apt/sources.list.d/kubernetes.list; \
    elif command -v zypper; then \
      zypper -n install dbus-1 iproute2 kmod openssh-server procps python3 sudo systemd udev && \
      zypper clean -a && \
      systemctl enable sshd && \
      printf '[old]\nname=old\nbaseurl=http://127.0.0.1:9/\n' > /etc/zypp/repos.d/kubernetes.repo; \
    else \
      printf 'minrate=50k\ntimeout=15\n' >> /etc/dnf/dnf.conf && \
      { dnf -q makecache || \
        sed -i 's/^mirrorlist=/#&/; s/^#\(baseurl=\)/\1/; s#=http://dl\.rocky#=https://dl.rocky#' /etc/yum.repos.d/rocky*.repo; } && \
      dnf install -y dbus-daemon iproute kmod openssh-server procps-ng python3 sudo systemd systemd-udev && \
      dnf clean all && \
      systemctl enable sshd && \
      printf '[old]\nname=old\nbaseurl=http://127.0.0.1:9/\n' > /etc/yum.repos.d/kubernetes.repo; \
    fi && \
    echo 'ubuntu ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/ubuntu
# It doesn't ask a DNS server for names without a dot, such as those of docker's containers
RUN systemctl mask systemd-resolved
# Swap belongs to the machine that runs the test, not to this container
RUN ln -sf /bin/true /usr/sbin/swapoff
STOPSIGNAL SIGRTMIN+3
ENTRYPOINT ["/sbin/init"]
