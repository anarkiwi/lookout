#!/bin/sh
set -eu
project=lookouttest$$
dir=$(mktemp -d "$PWD/.lookout-test.XXXXXX")
file=$dir/compose.yaml
stack() { docker compose -p "$project" -f "$file" "$@"; }
cleanup() {
    stack down -t 1
    rm -r "$dir"
}
trap cleanup EXIT
cat >"$file" <<'YAML'
services:
  test:
    image: busybox:1.36.1
    network_mode: none
    read_only: true
    cap_drop: [ALL]
    command: ["sleep", "600"]
    stop_grace_period: 1s
    healthcheck:
      test: ["CMD", "true"]
      interval: 1s
      timeout: 1s
      retries: 3
YAML
digest=sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028
echo '[1/3] Create isolated service'
stack up -d --wait --wait-timeout 45
image() { docker inspect -f '{{.Image}}' "$(stack ps -q test)"; }
old=$(image)
cat >"$dir/probe" <<SCRIPT
#!/bin/sh
docker compose -p "$project" -f "$file" exec -T test busybox | grep -q 'BusyBox v1.36.1'
SCRIPT
chmod 700 "$dir/probe"
printf '[{"name":"test","digest":"%s"}]\n' "$digest" >"$dir/batch"
deploy() {
    cat >"$dir/policy" <<JSON
[{"name":"test","image":"docker.io/library/busybox:1.36.1","file":"$file","project":"$project","mode":"approved","approved":"$digest","probe":"$1"}]
JSON
    ./lookout apply "$dir/policy" "$2" <"$dir/batch"
}
mkdir -m 700 "$dir/fail" "$dir/pass"
echo '[2/3] Reject unhealthy release, restore previous digest and quarantine'
if deploy "$dir/probe" "$dir/fail"; then exit 1; fi
grep -q rolled_back "$dir/fail/lookout.prom"
test "$(image)" = "$old"
deploy "$dir/probe" "$dir/fail"
grep -q quarantined "$dir/fail/lookout.prom"
echo '[3/3] Verify healthy rollout and repeat without recreating'
deploy /bin/true "$dir/pass"
test "$(image)" != "$old"
id=$(stack ps -q test)
deploy /bin/true "$dir/pass"
test "$(stack ps -q test)" = "$id"
grep -q current "$dir/pass/lookout.prom"
