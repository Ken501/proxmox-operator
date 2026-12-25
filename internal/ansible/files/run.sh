#!/bin/sh
# Runs the generated playbook and leaves one "<host> <result> [task]" line per host in
# the termination message, where the operator reads it. The task is the one the host
# failed on, cut short to fit 40 hosts in the message's 4 KiB.
set -uo pipefail
cd /run/pvekit || exit
set -- -i inventory.json -e @variables.json
[ -f files.json ] && set -- "$@" -e @files.json
[ -f join.json ] && set -- "$@" -e @join.json
[ -f /run/variables/variables ] && set -- "$@" -e @/run/variables/variables
ansible-playbook "$@" site.yaml 2>&1 | tee /tmp/run.log
rc=$?
awk '/^(TASK|RUNNING HANDLER) \[/ {
    task = $0
    sub(/^[^[]*\[/, "", task)
    sub(/\] \**$/, "", task)
  }
  /^(fatal|failed): \[/ {
    host = $0
    sub(/^[^[]*\[/, "", host)
    sub(/[] ].*/, "", host)
    failed[host] = task
  }
  /^PLAY RECAP/ { recap = 1; next }
  recap && / ok=/ {
    result = "ok"
    if ($0 !~ /unreachable=0/) result = "unreachable"
    else if ($0 !~ /failed=0/) result = "failed"
    order[++n] = $1
    results[$1] = result
    if (result != "ok") bad++
  }
  END {
    max = bad > 10 ? 20 : 100
    for (i = 1; i <= n; i++) {
      host = order[i]
      line = host " " results[host]
      if (results[host] != "ok" && failed[host] != "") line = line " " substr(failed[host], 1, max)
      print line
    }
  }' /tmp/run.log > /dev/termination-log
exit "$rc"
