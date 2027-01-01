#!/usr/bin/env bash
# The failover measurement at production's timing (#66): the failure test's good case
# ("leader killed") at assignd's production tick, bench/summarize_failover.py's RUNS times,
# one at a time, each against a fresh three-replica group that the test starts.
#
#   bash bench/failover.sh
#
# It builds the test binary once from the clean HEAD, which must be on origin/main, into a
# folder of its own under TMPDIR (by default /tmp, on Linux's own disk, not the Windows
# drive, where the replicas' code would load over a network file system; a TMPDIR
# elsewhere is not refused), and runs it from cmd/assignd, as go test does, with
# GEODISPATCH_FAILURE_TICK=production (the test then runs the good case only), pinned to
# CPUs 0-7, each run under a timeout. The tests' temporary files go in that folder too,
# which the script removes at its end. Each run gets a folder of its own,
# runN, in the records folder: run.status ("started; did not finish" before it, then how
# the test ended), commit (HEAD, written only if the tree is still clean at HEAD after the
# run), machine (where it ran), clocks (the run's elapsed time by the wall clock and by the
# monotonic clock, which does not count a sleep), binary (who built the test binary),
# memory (the memory available before it, and where that figure came from), load (the load
# average before it), and the test's leader-killed.json and .csv; the folder itself gets
# attempt-started (when its first run started). A run is made
# at most once per commit, never again: a later call skips every run that has a
# run.status, and checks it again. At the end the records are copied into
# bench/results/phase1-failover, to be committed as they are, with the summary and a list
# of every attempt, at every commit (attempts.md).
#
# It holds the same lock as bench/phase1.sh, so that it never runs beside the Phase 1
# measurements; a run left going after its runner was killed with SIGKILL keeps the lock
# (its processes inherit it) until its timeout ends it. Before each run, it stops if the
# tree is not clean (untracked files included) or HEAD moved, or if less than 3 GB of
# memory is available; it refuses any build flag in GOFLAGS but -buildvcs, and any of
# the Go variables that change a build or a run (GOWORK, GOEXPERIMENT, CGO_ENABLED,
# GODEBUG, GOMAXPROCS, GOGC, GOMEMLIMIT) set in the environment (not those set with
# go env -w), and the tests' switch GEODISPATCH_TEST_BATCH (the runs measure the
# replicas as assignd runs them by default, batched); it builds with GOWORK=off. A
# signal to it (INT, TERM or HUP, unless it was started with that signal ignored, as a
# background job of a script ignores INT) stops the run in progress and every run after
# it. Nothing it copies into the repository
# names a local path. Only 127.0.0.1 is used.
set -euo pipefail
shopt -s nullglob

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
clean() { [ -z "$(git status --porcelain --untracked-files=all)" ]; }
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
# FAILOVER_CPUS the CPUs 0-7, for the script's own tests (which also put a fake go first
# on PATH). The last two are refused without FAILOVER_EVIDENCE; each run records who
# built its binary, where its memory figure came from, and its CPUs, and counts only if
# the script built the binary itself and the figure came from /proc/meminfo
# (bench/summarize_failover.py). A call with FAILOVER_EVIDENCE is the tests', not a
# measurement, and says so in its list of attempts, which covers only the folder it used.
for hook in FAILOVER_MEMINFO FAILOVER_CPUS; do
  if [ -z "${FAILOVER_EVIDENCE:-}" ] && [ -n "${!hook:-}" ]; then
    echo "failover.sh: $hook is for the script's tests, with FAILOVER_EVIDENCE; unset it" >&2
    exit 1
  fi
done
for v in GOWORK GOEXPERIMENT CGO_ENABLED GODEBUG GOMAXPROCS GOGC GOMEMLIMIT; do
  if [ -n "${!v:-}" ]; then
    echo "failover.sh: $v is set; a measurement builds and runs without it (unset $v)" >&2
    exit 1
  fi
done
# GEODISPATCH_TEST_BATCH=off makes the failure test run its replicas with batching off
# (the tests' second mode); a measurement runs them batched, as assignd does by default.
if [ -n "${GEODISPATCH_TEST_BATCH:-}" ]; then
  echo "failover.sh: GEODISPATCH_TEST_BATCH is set; a measurement runs the replicas batched, the default (unset GEODISPATCH_TEST_BATCH)" >&2
  exit 1
fi
# The binary is built as the tests build it: no -race or other build flag but -buildvcs.
goflags="$(go env GOFLAGS 2>/dev/null || true)"
for f in $goflags; do
  case "$f" in
    -buildvcs|-buildvcs=true|-buildvcs=false) ;;
    *) echo "failover.sh: GOFLAGS has $f; a measurement builds without it (unset GOFLAGS)" >&2; exit 1 ;;
  esac
done
if [ -n "${FAILOVER_EVIDENCE:-}" ]; then
  base="$FAILOVER_EVIDENCE"
  folder=FAILOVER_EVIDENCE
else
  folder=default
  windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r' || true)"
  [ -n "$windows" ] || { echo "failover.sh: not in WSL; a measurement runs in WSL (FAILOVER_EVIDENCE, another folder, is for the script's tests, and its runs are not a measurement)" >&2; exit 1; }
  base="$(wslpath "$windows")/geodispatch/evidence"
fi
# Absolute, so that the runs, made from cmd/assignd, write where the script does.
base="$(realpath -m "$base")"
meminfo="${FAILOVER_MEMINFO:-/proc/meminfo}"
cpus="${FAILOVER_CPUS:-0-7}"
if [ -z "${FAILOVER_CPUS:-}" ] && [ "$(nproc --all)" -lt 8 ]; then
  echo "failover.sh: the machine has $(nproc --all) CPUs; the runs are pinned to CPUs 0-7" >&2
  exit 1
fi
evidence="$base/$(date -u +%F)/failover-$(date -u +%Y%m%dT%H%M%SZ)"
# The attempt's folder is made only just before its first run (see below), so that a
# call refused before it runs nothing leaves no attempt behind.
results="$base/phase1-failover-results/${head:0:12}"
mkdir -p "$evidence"
exec 9> "$base/phase1.lock"
if ! flock -n 9; then
  echo "failover.sh: another measurement is running; stopping" >&2
  exit 1
fi
runs="$(python3 bench/summarize_failover.py --runs)"
# A work folder left by an earlier call that was killed (its trap never ran) is listed.
for old in "${TMPDIR:-/tmp}"/failover-work.*; do
  echo "failover.sh: left by an earlier call that was killed (remove it): $old" >&2
done
work="$(realpath "$(mktemp -d -t failover-work.XXXXXX)")"
trap 'rm -rf "$work"' EXIT
# A signal stops the run in progress (timeout, in a process group of its own, passes it
# on to the test and its replicas) and ends the script, so no later run starts.
child=""
stop() {
  trap - INT TERM HUP
  if [ -n "$child" ]; then
    kill -TERM "$child" 2>/dev/null || true
    wait "$child" 2>/dev/null || true
  fi
  echo "failover.sh: stopped by a signal; the run in progress does not count" >&2
  exit 130
}
trap stop INT TERM HUP
mkdir -p "$work/tmp"
started="$work/started"
: > "$started"
bin="$work/assignd.test"
GOWORK=off go test -c -o "$bin" ./cmd/assignd
built="built by failover.sh from $head"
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
  if [ ! -e "$results/attempt-started" ]; then
    mkdir -p "$results"
    date -u +%Y-%m-%dT%H:%M:%SZ > "$results/attempt-started"
  fi
  mkdir -p "$dir"
  load="$(cut -d' ' -f1-3 /proc/loadavg)"
  echo "failover.sh: run $run ($(date -u +%H:%M:%S), load average $load), CPUs $cpus" | tee "$log"
  echo "started; did not finish" > "$dir/run.status"
  echo "$built" > "$dir/binary"
  if [ "$meminfo" = /proc/meminfo ]; then from=/proc/meminfo; else from="FAILOVER_MEMINFO (a test)"; fi
  echo "MemAvailable $avail MiB before the run, from $from" > "$dir/memory"
  echo "load average before the run: $load" > "$dir/load"
  # Where it ran, in words that name no local path: the kernel, the CPU model, the
  # memory, the CPUs it was pinned to (the mask asked of taskset), and the Go that built
  # the binary. The file system of the replicas' data is in the test's own report
  # (DataFS), from the folder it used.
  printf 'kernel %s; %s; %s MiB memory; CPUs %s of %s; %s, GOFLAGS=%s\n' "$(uname -r)" \
    "$(sed -n 's/^model name[[:space:]]*: //p' /proc/cpuinfo | head -1)" \
    "$(awk '/MemTotal/ {print int($2 / 1024)}' /proc/meminfo)" "$cpus" "$(nproc --all)" \
    "$(go version 2>/dev/null | cut -d' ' -f3- || echo 'go: not found')" "$goflags" > "$dir/machine"
  status=0
  w0="$(date -u +%s.%N)" m0="$(mono)"
  # From cmd/assignd, as go test runs it (env -C, not a subshell: the test binary's
  # parent's parent is this script). In the background, so that a signal to the script
  # is handled at once (wait returns), not after the run.
  TMPDIR="$work/tmp" GEODISPATCH_FAILURE_TICK=production GEODISPATCH_FAILURE_OUT="$dir" \
    taskset -c "$cpus" env -C cmd/assignd timeout -k 10 300 "$bin" -test.run '^TestFailureLeaderKilledUnderLoad$/^leader_killed$' \
    -test.count=1 -test.v >> "$log" 2>&1 &
  child=$!
  wait "$child" || status=$?
  child=""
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
summarized=yes
python3 bench/summarize_failover.py bench/results/phase1-failover || summarized=no
python3 bench/summarize_failover.py --attempts "$base/phase1-failover-results" "${head:0:12}" "$folder" > bench/results/phase1-failover/attempts.md
# A run cut off by its timeout can leave the replicas' boot markers in /dev/shm, and the
# test's data folder in the home folder (its fallback when the temporary folder is not on
# a local disk).
left="$(find /dev/shm "$HOME" -maxdepth 1 -name 'assignd-test-*' -newer "$started" 2>/dev/null || true)"
[ -z "$left" ] || printf 'failover.sh: left by the runs (remove them): %s\n' "$left" >&2
if [ ${#failed[@]} != 0 ]; then
  printf 'failover.sh: did not count: %s\n' "${failed[@]}" >&2
  exit 1
fi
if [ "$summarized" != yes ]; then
  echo "failover.sh: every run counts, but the summary does not report them in full (see summary.md)" >&2
  exit 1
fi
