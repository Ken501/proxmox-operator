#!/usr/bin/env bash
# Runs all tests; `make test` calls it. The tests of internal/controller mostly wait for their API
# server, so they run in groups side by side, each with an API server of its own.
set -euo pipefail

groups=${TEST_GROUPS:-4}
timeout=20m # of each group; go test's default of 10m is too short on a busy runner
slow=./internal/controller

dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT

go list ./... | grep -v '/internal/controller$' | xargs go test -timeout "$timeout" -coverprofile "$dir/others.cover"

# Builds the tests once, and lists them.
go test -cover -c -o "$dir/tests" "$slow"
(cd "$slow" && "$dir/tests" -test.list .) | grep -E '^(Test|Example|Fuzz)' | sort > "$dir/all"
echo "$(wc -l < "$dir/all") tests in $slow, in $groups groups"

pids=()
for ((g = 0; g < groups; g++)); do
  names=$(awk -v g="$g" -v n="$groups" 'NR % n == g' "$dir/all" | paste -sd'|')
  [ -n "$names" ] || continue
  (cd "$slow" && "$dir/tests" -test.v -test.timeout "$timeout" -test.coverprofile "$dir/$g.cover" -test.run "^($names)\$") > "$dir/$g.log" 2>&1 &
  pids+=("$!:$g")
done

failed=0
for p in "${pids[@]}"; do
  g=${p#*:}
  if wait "${p%:*}"; then
    echo "group $g: ok"
  else
    failed=1
    echo "group $g: FAILED"
    grep -v '^=== ' "$dir/$g.log"
  fi
done
[ "$failed" = 0 ] || exit 1

# A test that no group ran must not go unnoticed.
sed -nE 's/^--- (PASS|SKIP): ([^ ]+) .*/\2/p' "$dir"/*.log | sort | diff "$dir/all" - || {
  echo "not every test ran exactly once"
  exit 1
}
cat "$dir/others.cover" <(grep -hv '^mode:' "$dir"/[0-9]*.cover) > cover.out
