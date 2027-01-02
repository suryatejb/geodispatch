#!/usr/bin/env bash
# The Phase 1 measurements: every setting of bench/summarize_phase1.py, three runs each,
# one at a time, each against a fresh three-replica group (tools/assigntest.sh).
#
#   bash bench/phase1.sh [setting-prefix...]
#
# With prefixes, only the settings whose names start with one of them run: a trial. A
# trial's runs are not taken in the rounds of a whole call, so they stay in a trials folder
# of their own, which nothing copies into the repo, and a whole call never reuses them. A
# call without prefixes stages its runs in the records folder, copies them into
# bench/results/phase1 at the end, to be committed as they are, and writes the summary
# there, with a list of the attempts, one line per commit (attempts.md).
#
# Every run is made at most once per commit in its folder (once as a trial, once in the
# records, which only a whole call makes), never again. Before it starts, the script writes
# runN.status ("started; did not finish") in its folder, and runN.memory (the memory
# available before it, and where that figure came from), and after it, how
# tools/assigntest.sh ended ("exit 0" if cleanly); the result, if there is one, goes
# beside it as runN.json, whether it counts or not. A later call skips every run that has
# a runN.status, and lists again the ones that did not count. So a run that left no
# result, that was invalid, whose script did not end cleanly, or that was cut off is
# recorded as it is and stays in the summary as a run that did not count.
#
# The settings are taken in rounds (run 1 of every setting, then run 2, ...), so that a
# slow drift of the machine spreads over all settings alike. Measurements come only from
# main: the script refuses a HEAD that origin/main does not contain (fetch first if main
# moved), and holds a lock so that no second call runs beside it. Before each run, it
# stops if the tree is not clean (see clean), HEAD moved, the Go set-up changed (see
# gocheck), or less than 3 GB of memory is available, and it logs the load average; after
# each run that leaves a result, it stops if the result was built from another commit, or
# if the Go set-up changed, was refused or could not be read (the run then does not
# count). It refuses these Go variables set in the environment: GOWORK, GOEXPERIMENT,
# CGO_ENABLED, GODEBUG, GOMAXPROCS, GOGC and GOMEMLIMIT; gocheck refuses the build
# settings it lists wherever they were set (the environment or go env -w); and the runs
# build with GOWORK=off. A signal to it (INT, TERM or HUP) stops the run in progress and
# every run after it. A whole call fails if its runs count but the summary finds a
# problem. Nothing it writes names a local path. Only 127.0.0.1 is used.
set -euo pipefail
shopt -s nullglob

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
# A result must name the clean commit it came from, and Go builds every .go file in a
# package's folder: so no uncommitted or untracked file (even one a local setting hides
# from git status), no ignored Go source or module file, or other file a Go build can take
# from a package's folder (C, C++, Objective-C, assembly, Fortran and SWIG sources and
# headers, and .syso objects, which are linked in as they are), and no tracked file marked
# assume-unchanged or skip-worktree. Each listing is read whole (git itself picks the Go
# files), never cut short by grep -q in a pipe, where git, killed by SIGPIPE, would turn
# a listing with a match into "clean" under pipefail; and a git that fails means not
# clean. The ignored check also refuses Go files no build includes (_test.go files,
# testdata): it errs on the side of refusing. why says what it found.
gobuildglobs=()
for e in c cc cxx cpp m h hh hpp hxx s S sx f F for f90 swig swigcxx syso; do
  gobuildglobs+=(":(glob)**/*.$e")
done
why=""
clean() {
  local out
  out="$(git status --porcelain --untracked-files=all)" || { why="git status failed"; return 1; }
  [ -z "$out" ] || { why="git status shows: $(head -3 <<< "$out" | paste -sd' ' -)"; return 1; }
  out="$(git ls-files --others --ignored --exclude-standard -- ':(glob)**/*.go' ':(glob)**/go.mod' \
    ':(glob)**/go.sum' ':(glob)**/go.work' ':(glob)**/go.work.sum' "${gobuildglobs[@]}")" ||
    { why="git ls-files failed"; return 1; }
  [ -z "$out" ] || { why="ignored Go files: $(head -3 <<< "$out" | paste -sd' ' -)"; return 1; }
  out="$(git ls-files -v)" || { why="git ls-files -v failed"; return 1; }
  out="$(grep -E '^([a-z]|S) ' <<< "$out" || true)"
  [ -z "$out" ] || { why="files marked assume-unchanged or skip-worktree: $(head -3 <<< "$out" | cut -c3- | paste -sd' ' -)"; return 1; }
}
head="$(git rev-parse HEAD)"
if ! clean; then
  echo "phase1.sh: the tree is not clean ($why)" >&2
  exit 1
fi
if ! git merge-base --is-ancestor HEAD origin/main 2>/dev/null; then
  echo "phase1.sh: HEAD is not on origin/main; measurements come only from main (fetch first if main moved)" >&2
  exit 1
fi
# PHASE1_EVIDENCE replaces the evidence folder, and PHASE1_MEMINFO /proc/meminfo, for the
# script's own tests. PHASE1_MEMINFO is refused without PHASE1_EVIDENCE, and each run
# records where its memory figure came from: a run counts only if it came from
# /proc/meminfo (bench/summarize_phase1.py).
if [ -z "${PHASE1_EVIDENCE:-}" ] && [ -n "${PHASE1_MEMINFO:-}" ]; then
  echo "phase1.sh: PHASE1_MEMINFO is for the script's tests, with PHASE1_EVIDENCE; unset it" >&2
  exit 1
fi
for v in GOWORK GOEXPERIMENT CGO_ENABLED GODEBUG GOMAXPROCS GOGC GOMEMLIMIT; do
  if [ -n "${!v:-}" ]; then
    echo "phase1.sh: $v is set; a measurement builds and runs without it (unset $v)" >&2
    exit 1
  fi
done
# The Go set-up, wherever it was made (the environment or go env -w): any word in GOFLAGS
# but -buildvcs or -buildvcs=true (-buildvcs=false would leave the results without the
# commit they were built from, so no run could count), and a GOEXPERIMENT, CGO_ENABLED,
# GOAMD64, GOFIPS140, GOARCH or GOOS other than Go's default, are refused, and so is a go
# that fails to answer. Every go call here uses GOWORK=off, as the builds do. gocheck sets
# gosetup, the Go version and those settings. It runs here, and again before every run
# and after every run that leaves a result, since each run builds afresh (two builds, each reading the set-up when it
# starts): a change before or during a run's builds is seen after it, and that run does
# not count. The set-up must stay the one the call started with, and the one recorded
# with the attempt (go-setup), which a later call at the same commit must have too. Not
# refused: CC and the other CGO_ variables, and a GOTOOLCHAIN (recorded, so a change
# between calls is refused). A change made during a run and undone before its end is not
# seen.
gosetup=""
gocheck() {
  local goflags changed f v words version settings
  goflags="$(GOWORK=off go env GOFLAGS)" || { echo "phase1.sh: go env GOFLAGS failed; stopping" >&2; return 1; }
  read -ra words <<< "$goflags"
  for f in "${words[@]}"; do
    case "$f" in
      -buildvcs|-buildvcs=true) ;;
      *) echo "phase1.sh: GOFLAGS has $f; a measurement builds without it (unset GOFLAGS, or go env -u GOFLAGS)" >&2; return 1 ;;
    esac
  done
  changed="$(GOWORK=off go env -changed)" || { echo "phase1.sh: go env -changed failed; stopping" >&2; return 1; }
  for v in GOEXPERIMENT CGO_ENABLED GOAMD64 GOFIPS140 GOARCH GOOS; do
    if grep -q "^$v=" <<< "$changed"; then
      echo "phase1.sh: $v is not Go's default ($(grep "^$v=" <<< "$changed")); a measurement builds with the default" >&2
      return 1
    fi
  done
  version="$(GOWORK=off go version)" || { echo "phase1.sh: go version failed; stopping" >&2; return 1; }
  settings="$(GOWORK=off go env GOFLAGS GOTOOLCHAIN GOEXPERIMENT CGO_ENABLED GOAMD64 GOFIPS140 GOOS GOARCH)" ||
    { echo "phase1.sh: go env failed; stopping" >&2; return 1; }
  gosetup="$version; $(paste -sd' ' - <<< "$settings")"
}
gocheck || exit 1
gosetup_start="$gosetup"
# A call with PHASE1_EVIDENCE is the tests', not a measurement: it says so in its list of
# attempts, which covers only the folder it used, and in its summary.
if [ -n "${PHASE1_EVIDENCE:-}" ]; then
  base="$PHASE1_EVIDENCE"
  folder=PHASE1_EVIDENCE
else
  folder=default
  windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r' || true)"
  [ -n "$windows" ] || { echo "phase1.sh: not in WSL; a measurement runs in WSL (PHASE1_EVIDENCE, another folder, is for the script's tests, and its runs are not a measurement)" >&2; exit 1; }
  base="$(wslpath "$windows")/geodispatch/evidence"
fi
base="$(realpath -m "$base")"
meminfo="${PHASE1_MEMINFO:-/proc/meminfo}"
evidence="$base/$(date -u +%F)/phase1-$(date -u +%Y%m%dT%H%M%SZ)"
if [ $# = 0 ]; then
  results="$base/phase1-results/${head:0:12}"
else
  results="$base/phase1-trials/${head:0:12}"
fi
# The results folder is made only just before its first run (see below), so that a call
# refused before it runs nothing leaves no attempt behind.
mkdir -p "$evidence"
# One call at a time on this machine, whatever its commit: a second one would share the
# CPUs (and, at the same commit, the staging folder).
exec 9> "$base/phase1.lock"
if ! flock -n 9; then
  echo "phase1.sh: another call is running; stopping" >&2
  exit 1
fi
if [ -e "$results/attempt-started" ] && [ ! -f "$results/go-setup" ]; then
  echo "phase1.sh: this commit's attempt has no go-setup recorded, so its Go set-up can't be compared; stopping (a new commit on main starts a new attempt)" >&2
  exit 1
fi
if [ -f "$results/go-setup" ] && [ "$(cat "$results/go-setup")" != "$gosetup" ]; then
  echo "phase1.sh: the Go set-up is not the one this attempt started with: $(cat "$results/go-setup"), now $gosetup; stopping (restore it, or a new commit on main starts a new attempt)" >&2
  exit 1
fi
# A signal stops the run in progress (tools/assigntest.sh, sent TERM, stops its replicas
# and its generator as it exits) and ends the script, so no later run starts. A signal
# ignored when the script started (INT, for a background job of a script) can't be
# trapped.
child=""
stop() {
  trap - INT TERM HUP
  if [ -n "$child" ]; then
    kill -TERM "$child" 2>/dev/null || true
    wait "$child" 2>/dev/null || true
  fi
  echo "phase1.sh: stopped by a signal; the run in progress does not count" >&2
  exit 130
}
trap stop INT TERM HUP
only=("$@")
wanted() {
  [ ${#only[@]} = 0 ] && return 0
  local p
  for p in "${only[@]}"; do [[ "$1" == "$p"* ]] && return 0; done
  return 1
}

mapfile -t lines < <(python3 bench/summarize_phase1.py --settings)
[ ${#lines[@]} = 8 ] || { echo "phase1.sh: expected 8 settings, got ${#lines[@]}" >&2; exit 1; }
matched=0
for line in "${lines[@]}"; do if wanted "${line%% *}"; then matched=$((matched + 1)); fi; done
[ "$matched" -gt 0 ] || { echo "phase1.sh: no setting starts with: $*" >&2; exit 1; }
mapfile -t placement < <(python3 bench/summarize_phase1.py --placement)
runs="$(python3 -c 'import sys; sys.path.insert(0, "bench"); import summarize_phase1 as s; print(s.RUNS)')"
failed=()
for run in $(seq "$runs"); do
  for line in "${lines[@]}"; do
    name="${line%% *}" rest="${line#* }"
    server_flags="${rest%% | *}" loadgen_flags="${rest#* | }"
    wanted "$name" || continue
    dest="$results/$name/run$run.json" status_file="$results/$name/run$run.status"
    if [ -f "$status_file" ]; then
      echo "phase1.sh: $name run $run: recorded before ($(cat "$status_file")); not run again"
      python3 bench/summarize_phase1.py --check "$dest" "$name" || failed+=("$name run $run")
      continue
    fi
    if ! clean; then
      echo "phase1.sh: the tree changed during the runs: it is not clean ($why); stopping" >&2
      exit 1
    fi
    gocheck || exit 1
    if [ "$gosetup" != "$gosetup_start" ]; then
      echo "phase1.sh: the Go set-up changed during the runs: $gosetup_start, now $gosetup; stopping" >&2
      exit 1
    fi
    if [ "$(git rev-parse HEAD)" != "$head" ]; then
      echo "phase1.sh: HEAD moved during the runs: it is not $head; stopping" >&2
      exit 1
    fi
    avail="$(awk '/MemAvailable/ {print int($2 / 1024)}' "$meminfo")"
    if [ "${avail:-0}" -lt 3072 ]; then
      echo "phase1.sh: only ${avail:-no} MiB of memory available, under 3 GB; stopping" >&2
      exit 1
    fi
    log="$evidence/$name-run$run.out"
    # The log is named relative to the evidence base, so that no local path is written.
    logname="${evidence#"$base"/}/$name-run$run.out"
    echo "phase1.sh: $name run $run ($(date -u +%H:%M:%S), load average $(cut -d' ' -f1-3 /proc/loadavg)): assignd $server_flags; assignload $loadgen_flags -seed $run" | tee "$log"
    if [ ! -e "$results/attempt-started" ]; then
      # attempt-started last: an attempt with a start always has the other two.
      mkdir -p "$results"
      echo "$gosetup" > "$results/go-setup"
      echo "$folder" > "$results/evidence-folder"
      date -u +%Y-%m-%dT%H:%M:%SZ > "$results/attempt-started"
    fi
    mkdir -p "$results/$name"
    echo "started; did not finish" > "$status_file"
    if [ "$meminfo" = /proc/meminfo ]; then from=/proc/meminfo; else from="PHASE1_MEMINFO (a test)"; fi
    echo "MemAvailable $avail MiB before the run, from $from" > "$results/$name/run$run.memory"
    status=0
    # shellcheck disable=SC2086 # the flags are lists of words
    # In the background, so that a signal to the script is handled at once (wait returns).
    env -u ASSIGNTEST_BIN_DIR GOWORK=off GEODISPATCH_EVIDENCE="$evidence" SERVER_FLAGS="$server_flags" \
      REPLICA_CPUS="${placement[0]}" LOADGEN_CPUS="${placement[1]}" \
      bash tools/assigntest.sh "phase1-$name-run$run" $loadgen_flags -seed "$run" >> "$log" 2>&1 &
    child=$!
    wait "$child" || status=$?
    child=""
    result="$(sed -n 's/^result: //p' "$log")"
    if [ -z "$result" ]; then
      echo "exit $status, no result; see $logname in the evidence folder" > "$status_file"
      echo "phase1.sh: $name run $run left no result (exit status $status); see $log" >&2
      failed+=("$name run $run")
      continue
    fi
    cp "$result" "$dest"
    built="$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1])).get("git_commit"))' "$dest")"
    # The status is written once, after the comparison, so that a cut-off script never
    # leaves "exit 0" beside a result from another commit.
    # bench/check_phase1_results.sh matches this status and the two Go set-up ones below as
    # they are written here (BUILT, GOSTOP): a change to one needs a change to the other.
    if [ "$built" != "$head" ]; then
      echo "exit $status; built from $built, not $head" > "$status_file"
      echo "phase1.sh: $name run $run was built from $built, not $head; stopping" >&2
      exit 1
    fi
    # The Go set-up again, after the run: a change after the check before it, or during
    # its builds, may have built this run from another set-up, so the run does not count.
    # gocheck's refusal goes to the run's log too, which the status names.
    if ! gocheck 2>> "$log"; then
      tail -n 1 "$log" >&2
      echo "exit $status; the Go set-up after the run was refused or could not be read; see $logname in the evidence folder" > "$status_file"
      echo "phase1.sh: $name run $run does not count: the Go set-up after it was refused or could not be read; stopping" >&2
      exit 1
    fi
    if [ "$gosetup" != "$gosetup_start" ]; then
      echo "exit $status; the Go set-up changed during the run" > "$status_file"
      echo "phase1.sh: the Go set-up changed during the runs: $gosetup_start, now $gosetup; stopping" >&2
      exit 1
    fi
    echo "exit $status" > "$status_file"
    python3 bench/summarize_phase1.py --check "$dest" "$name" || failed+=("$name run $run")
  done
done

if [ ${#only[@]} = 0 ]; then
  rm -rf bench/results/phase1
  mkdir -p bench/results/phase1
  cp -r "$results"/. bench/results/phase1/
  summarized=yes
  python3 bench/summarize_phase1.py bench/results/phase1 || summarized=no
  # Every whole call's attempt recorded in this evidence folder, at every commit.
  python3 bench/summarize_phase1.py --attempts "$base/phase1-results" "${head:0:12}" "$folder" > bench/results/phase1/attempts.md
fi
if [ ${#failed[@]} != 0 ]; then
  printf 'phase1.sh: did not count: %s\n' "${failed[@]}" >&2
  exit 1
fi
if [ "${summarized:-yes}" != yes ]; then
  echo "phase1.sh: every run counts, but the summary finds a problem (see summary.md)" >&2
  exit 1
fi
