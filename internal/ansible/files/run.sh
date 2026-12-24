#!/bin/sh
# Runs the generated playbook and leaves one "<host> <result>" line per host in the
# termination message, where the operator reads it.
set -uo pipefail
cd /run/pvekit || exit
set -- -i inventory.json -e @variables.json
[ -f join.json ] && set -- "$@" -e @join.json
[ -f /run/variables/variables ] && set -- "$@" -e @/run/variables/variables
ansible-playbook "$@" site.yaml 2>&1 | tee /tmp/run.log
rc=$?
awk '/^PLAY RECAP/ { recap = 1; next }
  recap && / ok=/ {
    result = "ok"
    if ($0 !~ /unreachable=0/) result = "unreachable"
    else if ($0 !~ /failed=0/) result = "failed"
    print $1, result
  }' /tmp/run.log > /dev/termination-log
exit "$rc"
