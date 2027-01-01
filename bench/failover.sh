#!/usr/bin/env bash
# The failover measurement at production's timing (#66): the failure test's good case
# ("leader killed") at assignd's production tick, bench/summarize_failover.py's RUNS times,
# one at a time, each against a fresh three-replica group that the test starts.
#
#   bash bench/failover.sh
#
# It builds the test binary once from the clean HEAD, which must be on origin/main, into a
# folder of its own on Linux's own disk (not the Windows drive, where the replicas' code
# would load over a network file system), and runs it from there with
# GEODISPATCH_FAILURE_TICK=production (the test then runs the good case only), pinned to
# FAILOVER_CPUS (default 0-7), each run under a timeout. The tests' temporary files go in
# that folder too, which the script removes at its end. Each run gets a folder of its own,
# runN, in the records folder: run.status ("started; did not finish" before it, then how
# the test ended), commit (HEAD, written only if the tree is still clean at HEAD after the
# run), machine (where it ran), clocks (the run's elapsed time by the wall clock and by the
# monotonic clock, which does not count a sleep), binary (who built the test binary), load
# (the load average before it), and the test's leader-killed.json and .csv. A run is made
# at most once per commit, never again: a later call skips every run that has a
# run.status, and checks it again. At the end the records are copied into
# bench/results/phase1-failover, to be committed as they are, with the summary and a list
# of every attempt, at every commit (attempts.md).
#
# It holds the same lock as bench/phase1.sh, so that it never runs beside the Phase 1
# measurements. Before each run, it stops if the tree is not clean or HEAD moved, or if
# less than 3 GB of memory is available. Nothing it copies into the repository names a
# local path. Only 127.0.0.1 is used.
set -euo pipefail
shopt -s nullglob

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
clean() { [ -z "$(git status --porcelain)" ]; }
head="$(git rev-parse HEAD)"
if ! clean; then
  echo "failover.sh: the tree is not clean (commit or remove what git status shows)" >&2
  exit 1
fi
if ! git merge-base --is-ancestor HEAD origin/main 2>/dev/null; then
  echo "failover.sh: HEAD is not on origin/main; measurements come only from main (fetch first if main moved)" >&2
  exit 1
fi
# FAILOVER_EVIDENCE replaces the evidence folder, FAILOVER_MEMINFO /proc/meminfo, and
# FAILOVER_TEST_BIN the test binary (not built then), for the script's own tests. The last
# two are refused without the first, so that one left set in a shell can't change a real
# measurement; the binary file of each run says which binary ran.
if [ -z "${FAILOVER_EVIDENCE:-}" ] && { [ -n "${FAILOVER_TEST_BIN:-}" ] || [ -n "${FAILOVER_MEMINFO:-}" ]; }; then
  echo "failover.sh: FAILOVER_TEST_BIN and FAILOVER_MEMINFO are for the script's tests, with FAILOVER_EVIDENCE; unset them" >&2
  exit 1
fi
if [ -n "${FAILOVER_EVIDENCE:-}" ]; then
  base="$FAILOVER_EVIDENCE"
else
  windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r' || true)"
  [ -n "$windows" ] || { echo "failover.sh: not in WSL; set FAILOVER_EVIDENCE to the evidence folder" >&2; exit 1; }
  base="$(wslpath "$windows")/geodispatch/evidence"
fi
meminfo="${FAILOVER_MEMINFO:-/proc/meminfo}"
cpus="${FAILOVER_CPUS:-0-7}"
evidence="$base/$(date -u +%F)/failover-$(date -u +%Y%m%dT%H%M%SZ)"
results="$base/phase1-failover-results/${head:0:12}"
mkdir -p "$results" "$evidence"
exec 9> "$base/phase1.lock"
if ! flock -n 9; then
  echo "failover.sh: another measurement is running; stopping" >&2
  exit 1
fi
runs="$(python3 bench/summarize_failover.py --runs)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/tmp"
started="$work/started"
: > "$started"
if [ -n "${FAILOVER_TEST_BIN:-}" ]; then
  bin="$FAILOVER_TEST_BIN"
  built="given by FAILOVER_TEST_BIN (a test of this script)"
else
  bin="$work/assignd.test"
  go test -c -o "$bin" ./cmd/assignd
  built="built by failover.sh from $head"
fi
# The binary must come from the clean HEAD: check again now that it is built.
if ! clean || [ "$(git rev-parse HEAD)" != "$head" ]; then
  echo "failover.sh: the tree or HEAD changed while the test binary was built; stopping" >&2
  exit 1
fi
mono() { python3 -c 'import time; print(f"{time.monotonic():.3f}")'; }
failed=()
for run in $(seq "$runs"); do
  dir="$results/run$run"
  if [ -f "$dir/run.status" ]; then
    echo "failover.sh: run $run: recorded before ($(cat "$dir/run.status")); not run again"
    python3 bench/summarize_failover.py --check "$dir" || failed+=("run $run")
    continue
  fi
  if ! clean; then
    echo "failover.sh: the tree changed during the runs: it is not clean; stopping" >&2
    exit 1
  fi
  if [ "$(git rev-parse HEAD)" != "$head" ]; then
    echo "failover.sh: HEAD moved during the runs: it is not $head; stopping" >&2
    exit 1
  fi
  avail="$(awk '/MemAvailable/ {print int($2 / 1024)}' "$meminfo")"
  if [ "${avail:-0}" -lt 3072 ]; then
    echo "failover.sh: only ${avail:-no} MiB of memory available, under 3 GB; stopping" >&2
    exit 1
  fi
  log="$work/run$run.out"
  logname="${evidence#"$base"/}/run$run.out"
  mkdir -p "$dir"
  load="$(cut -d' ' -f1-3 /proc/loadavg)"
  echo "failover.sh: run $run ($(date -u +%H:%M:%S), load average $load), CPUs $cpus" | tee "$log"
  echo "started; did not finish" > "$dir/run.status"
  echo "$built" > "$dir/binary"
  echo "load average before the run: $load" > "$dir/load"
  # Where it ran, in words that name no local path: the kernel, the CPU model, the memory,
  # the CPUs given and the disk type under the replicas' data (the test's temporary folder).
  # Where it ran, in words that name no local path: the kernel, the CPU model, the memory,
  # the CPUs given, and the Go that built the binary. The file system of the replicas'
  # data is in the test's own report (DataFS), from the folder it used.
  printf 'kernel %s; %s; %s MiB memory; CPUs %s of %s; %s, GOFLAGS=%s\n' "$(uname -r)" \
    "$(sed -n 's/^model name[[:space:]]*: //p' /proc/cpuinfo | head -1)" \
    "$(awk '/MemTotal/ {print int($2 / 1024)}' /proc/meminfo)" "$cpus" "$(nproc --all)" \
    "$(go version 2>/dev/null | cut -d' ' -f3- || echo 'go: not found')" "$(go env GOFLAGS 2>/dev/null || true)" > "$dir/machine"
  status=0
  w0="$(date -u +%s.%N)" m0="$(mono)"
  TMPDIR="$work/tmp" GEODISPATCH_FAILURE_TICK=production GEODISPATCH_FAILURE_OUT="$dir" \
    taskset -c "$cpus" timeout -k 10 300 "$bin" -test.run '^TestFailureLeaderKilledUnderLoad$/^leader_killed$' \
    -test.count=1 -test.v >> "$log" 2>&1 || status=$?
  w1="$(date -u +%s.%N)" m1="$(mono)"
  python3 -c 'import sys; a = [float(x) for x in sys.argv[1:]]; print(f"wall {a[1] - a[0]:.3f} monotonic {a[3] - a[2]:.3f}")' \
    "$w0" "$w1" "$m0" "$m1" > "$dir/clocks"
  cp "$log" "$evidence/run$run.out"
  # The commit is written only if the tree is still clean at HEAD, so that a run is never
  # credited to a commit it may not have been built from.
  if clean && [ "$(git rev-parse HEAD)" = "$head" ]; then
    echo "$head" > "$dir/commit"
  fi
  if [ "$status" = 0 ]; then
    echo "exit 0" > "$dir/run.status"
  else
    echo "exit $status; see $logname in the evidence folder" > "$dir/run.status"
  fi
  python3 bench/summarize_failover.py --check "$dir" || failed+=("run $run")
done

rm -rf bench/results/phase1-failover
mkdir -p bench/results/phase1-failover
cp -r "$results"/. bench/results/phase1-failover/
python3 bench/summarize_failover.py bench/results/phase1-failover || true
python3 bench/summarize_failover.py --attempts "$base/phase1-failover-results" > bench/results/phase1-failover/attempts.md
# A run cut off by its timeout can leave the replicas' boot markers in /dev/shm.
left="$(find /dev/shm -maxdepth 1 -name 'assignd-test-*' -newer "$started" 2>/dev/null || true)"
[ -z "$left" ] || printf 'failover.sh: left in /dev/shm by the runs (remove them): %s\n' "$left" >&2
if [ ${#failed[@]} != 0 ]; then
  printf 'failover.sh: did not count: %s\n' "${failed[@]}" >&2
  exit 1
fi
