#!/usr/bin/env bash
# The end-to-end test of assignments: one short, bounded assignload run against a real
# three-replica assignd group on this machine (tools/assigntest.sh, which builds both
# from this checkout), then tools/e2e_check.py on its result: that the run counts and
# that every check assignload makes ran. CI runs it on every push.
#
#   bash tools/e2e_assign.sh
#
# The run: 50 assigns a second for 15 s (5 s of warm-up), 200 vehicles, at most 64 in
# flight, evenly spaced, seed 1. The replicas run at the test clusters' timing, 50 ticks
# of 40 ms, not production's 10 of 100 ms, so that a stall of a shared CI runner can't
# start an election during the run (an election makes the run invalid; see the notes on
# the test clusters' timing). It is a check that the pieces work together, not a
# measurement: its numbers are not reported.
#
# Environment (defaults for a machine with at least four CPUs, as CI's runners have):
#   E2E_REPLICA_CPUS  three CPU lists of two CPUs each (default "0-1 2-3 0-1")
#   E2E_LOADGEN_CPUS  CPUs for assignload (default "2-3")
#   E2E_KEEP          a directory to copy the result and the replicas' logs into
#   E2E_ASSIGNTEST    for this script's own test only (tools/test_e2e_assign.sh): the
#                     run script to call in place of tools/assigntest.sh
#
# Exit status: 0 if the run ended cleanly and passed every check; otherwise not 0, with
# the reason on stderr. Everything it starts is stopped on exit (tools/assigntest.sh's
# trap), and the whole run is bounded by a timeout.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
[ "$(nproc)" -ge 4 ] || { echo "e2e_assign.sh: needs at least 4 CPUs, has $(nproc)" >&2; exit 2; }
out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT
status=0
GEODISPATCH_EVIDENCE="$out" REPLICA_CPUS="${E2E_REPLICA_CPUS:-0-1 2-3 0-1}" LOADGEN_CPUS="${E2E_LOADGEN_CPUS:-2-3}" \
  SERVER_FLAGS="-tick 40ms -election-ticks 50" \
  timeout 480 bash "${E2E_ASSIGNTEST:-tools/assigntest.sh}" e2e -duration 15s -warmup 5s -rate 50 -vehicles 200 \
  -max-in-flight 64 -arrivals even -seed 1 || status=$?
if [ -n "${E2E_KEEP:-}" ]; then
  mkdir -p "$E2E_KEEP"
  cp -r "$out"/. "$E2E_KEEP"/
fi
results=("$out"/*.json)
if [ ! -e "${results[0]}" ]; then
  echo "e2e_assign.sh: the run left no result (tools/assigntest.sh exit status $status)" >&2
  exit 1
fi
[ ${#results[@]} = 1 ] || { echo "e2e_assign.sh: expected one result, found ${#results[@]}" >&2; exit 1; }
# The checks run whatever the exit status, so that every problem is listed.
check=0
python3 tools/e2e_check.py "${results[0]}" "$(git rev-parse HEAD)" || check=$?
if [ "$status" != 0 ]; then
  echo "e2e_assign.sh: tools/assigntest.sh exited with status $status" >&2
  exit 1
fi
[ "$check" = 0 ] || exit 1
echo "e2e_assign.sh: the run counts, and every check ran"
