#!/bin/sh
# Makes this machine ready to become a template, once cloud-init is done with it.
failed() {
  log=/var/log/cloud-init-output.log
  { cloud-init status --long; tail -n 40 $log; echo "$1"; } > /dev/console 2>&1
  # The operator shows the end of this. The log itself ends with other things, such as the SSH keys
  { echo "$1"; grep -iE "error|fail|cannot|can't|unable|not found|no such|denied" $log | grep -v "cloudinit/config" | cut -c1-250 | tail -n 5; } > /run/pvekit-error 2>&1
  hostnamectl set-hostname pvekit-failed
  exit 1
}
cloud-init status --wait > /dev/null 2>&1
# 2 is a warning
[ $? != 1 ] || failed "cloud-init reports an error"

clean() {
  set -e
  # It would save its file again when the machine is shut down
  systemctl stop systemd-random-seed 2> /dev/null || true
  rm -f /etc/ssh/ssh_host_* /var/lib/systemd/random-seed /var/lib/systemd/credential.secret /root/.bash_history
  # The network settings of this machine, with its MAC address, and its leases
  rm -f /etc/netplan/50-cloud-init.yaml /etc/NetworkManager/system-connections/cloud-init-* \
    /etc/sysconfig/network-scripts/ifcfg-e* /etc/sysconfig/network/ifcfg-e* /etc/systemd/network/10-cloud-init-* \
    /etc/udev/rules.d/70-persistent-net.rules /var/lib/dhcp/* /var/lib/dhclient/* \
    /var/lib/NetworkManager/*lease* /var/lib/NetworkManager/secret_key
  rm -rf /var/log/journal/*
  cloud-init clean --logs
  [ -L /var/lib/dbus/machine-id ] || rm -f /var/lib/dbus/machine-id
  : > /etc/machine-id
  sync
}
(clean) > /run/pvekit-clean 2>&1
[ $? = 0 ] || failed "cleaning up: $(tail -n 3 /run/pvekit-clean)"
hostnamectl set-hostname pvekit-prepared
