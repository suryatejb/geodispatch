#!/usr/bin/env bash
# One load-generator run against a fresh indexd, each pinned to its own CPUs.
#
#   bash tools/loadtest.sh <label> [loadgen flags...]
#
# Environment:
#   SERVER_CPUS  CPUs for indexd (default 0-3)     LOADGEN_CPUS  CPUs for loadgen (default 4-7)
#   FAULTINJECT  set to 1 to build indexd with -tags faultinject
#   SERVER_FLAGS extra indexd flags, e.g. "-fault-pause-every 5s -fault-pause-for 200ms"
#   GEODISPATCH_EVIDENCE  output directory (default: the Windows evidence folder, from WSL)
#
# Both processes are stopped after at most 2 minutes. Only 127.0.0.1 is used.
set -euo pipefail

label="${1:?usage: loadtest.sh <label> [loadgen flags...]}"
shift
server_cpus="${SERVER_CPUS:-0-3}"
loadgen_cpus="${LOADGEN_CPUS:-4-7}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [ -z "${GEODISPATCH_EVIDENCE:-}" ]; then
  windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r')"
  GEODISPATCH_EVIDENCE="$(wslpath "$windows")/geodispatch/evidence/$(date +%F)"
fi
export GEODISPATCH_EVIDENCE
mkdir -p "$GEODISPATCH_EVIDENCE"

bin="$(mktemp -d)"
server=""
cleanup() {
  [ -n "$server" ] && kill "$server" 2>/dev/null || true
  rm -rf "$bin"
}
trap cleanup EXIT
tags=()
[ "${FAULTINJECT:-}" = 1 ] && tags=(-tags faultinject)
(cd "$root" && go build "${tags[@]}" -o "$bin/indexd" ./cmd/indexd && go build -o "$bin/loadgen" ./cmd/loadgen)

# shellcheck disable=SC2086 # SERVER_FLAGS is a list of flags
timeout 120 taskset -c "$server_cpus" "$bin/indexd" -listen 127.0.0.1:0 -metrics 127.0.0.1:0 ${SERVER_FLAGS:-} > "$bin/server.out" 2>&1 &
server=$!
for _ in $(seq 50); do
  grep -q 'grpc=' "$bin/server.out" && break
  sleep 0.1
done
target="$(grep -o 'grpc=[0-9.:]*' "$bin/server.out" | cut -d= -f2 || true)"
metrics="$(grep -o 'metrics=[0-9.:]*' "$bin/server.out" | cut -d= -f2 || true)"
[ -n "$target" ] && [ -n "$metrics" ] || { cat "$bin/server.out" >&2; exit 1; }
cat "$bin/server.out"

note="indexd on CPUs $server_cpus, loadgen on CPUs $loadgen_cpus (taskset); $(nproc --all) CPUs on the machine"
status=0
timeout 120 taskset -c "$loadgen_cpus" "$bin/loadgen" -target "$target" -metrics "http://$metrics/metrics" -label "$label" -note "$note" "$@" || status=$?
kill "$server"
wait "$server" 2>/dev/null || true
server=""
exit "$status"
