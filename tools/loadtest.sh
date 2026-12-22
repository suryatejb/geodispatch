#!/usr/bin/env bash
# One load-generator run against a fresh indexd, each pinned to its own CPUs.
#
#   bash tools/loadtest.sh <label> -duration <N>s [other loadgen flags...]
#
# Environment:
#   SERVER_CPUS  CPUs for indexd (default 0-3)     LOADGEN_CPUS  CPUs for loadgen (default 4-7)
#   FAULTINJECT  set to 1 to build indexd with -tags faultinject
#   SERVER_FLAGS extra indexd flags, e.g. "-fault-pause-every 5s -fault-pause-for 200ms"
#   GEODISPATCH_EVIDENCE  output directory (default: the Windows evidence folder, from WSL)
#
# -duration must be given in whole seconds ("60s"), so that the time limits can be worked
# out from it: the generator gets the run, 1 s of setup, its 15 s drain and a minute for its
# scrapes and files; the server gets 30 s more than that. Only 127.0.0.1 is used.
#
# Exit status: the generator's (3 means an invalid run), or 1 if the server was not
# running at the end, or did not stop cleanly. The server's output is saved beside the
# result, as <result>-server.log.
set -euo pipefail

label="${1:?usage: loadtest.sh <label> -duration <N>s [loadgen flags...]}"
shift
seconds=""
args=("$@")
for i in "${!args[@]}"; do
  case "${args[$i]}" in
    -duration=*|--duration=*) value="${args[$i]#*=}" ;;
    -duration|--duration) value="${args[$((i + 1))]:-}" ;;
    *) continue ;;
  esac
  [[ "$value" =~ ^([0-9]+)s$ ]] || { echo "loadtest.sh: -duration must be whole seconds, like 60s; got '$value'" >&2; exit 2; }
  seconds="${BASH_REMATCH[1]}"
done
[ -n "$seconds" ] || { echo "loadtest.sh: give -duration <N>s" >&2; exit 2; }
loadgen_limit=$((seconds + 1 + 15 + 60))
server_limit=$((loadgen_limit + 30))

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
  if [ -n "$server" ]; then kill "$server" 2>/dev/null || true; fi
  rm -rf "$bin"
}
trap cleanup EXIT
tags=()
[ "${FAULTINJECT:-}" = 1 ] && tags=(-tags faultinject)
(cd "$root" && go build "${tags[@]}" -o "$bin/indexd" ./cmd/indexd && go build -o "$bin/loadgen" ./cmd/loadgen)

# shellcheck disable=SC2086 # SERVER_FLAGS is a list of flags
timeout "$server_limit" taskset -c "$server_cpus" "$bin/indexd" -listen 127.0.0.1:0 -metrics 127.0.0.1:0 ${SERVER_FLAGS:-} > "$bin/server.out" 2>&1 &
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
timeout "$loadgen_limit" taskset -c "$loadgen_cpus" "$bin/loadgen" -target "$target" -metrics "http://$metrics/metrics" \
  -label "$label" -note "$note" "$@" | tee "$bin/loadgen.out" || status=${PIPESTATUS[0]}

server_status=0
if ! kill -0 "$server" 2>/dev/null; then
  wait "$server" || server_status=$?
  echo "loadtest.sh: indexd was not running at the end of the run (exit status $server_status)" >&2
  if [ "$server_status" = 0 ]; then server_status=1; fi
else
  kill -TERM "$server"
  wait "$server" || server_status=$?
  [ "$server_status" = 0 ] || echo "loadtest.sh: indexd did not stop cleanly (exit status $server_status)" >&2
fi
server=""
result="$(sed -n 's/^result: //p' "$bin/loadgen.out")"
if [ -n "$result" ]; then
  cp "$bin/server.out" "${result%.json}-server.log"
fi
if [ "$status" != 0 ]; then
  exit "$status"
fi
[ "$server_status" = 0 ] || exit 1
