#!/usr/bin/env bash
# The Phase 1 measurements: every setting of bench/summarize_phase1.py, three runs each,
# one at a time, each against a fresh three-replica group (tools/assigntest.sh).
#
#   bash bench/phase1.sh [setting-prefix...]
#
# With prefixes, only the settings whose names start with one of them run, and the results
# stay in the staging folder; a run without prefixes copies them into bench/results/phase1
# at the end, to be committed, and writes the summary there.
#
# Resumable: a run whose result is already in the staging folder is skipped if it passes
# the setting's checks and was built from this commit. A run that left no result, or one
# that does not pass, is recorded as failed and not retried. The settings are taken in
# rounds (run 1 of every setting, then run 2, ...), so that a slow drift of the machine
# spreads over all settings alike. Before each run, the script stops if less than 3 GB of
# memory is available. Only 127.0.0.1 is used.
set -euo pipefail
shopt -s nullglob

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
if [ -n "$(git status --porcelain)" ]; then
  # Go marks a build from a tree with any uncommitted or untracked file; a result must
  # name the clean commit it came from.
  echo "phase1.sh: the tree is not clean (commit or remove what git status shows)" >&2
  exit 1
fi
head="$(git rev-parse HEAD)"
# PHASE1_EVIDENCE replaces the evidence folder, for the script's own tests.
if [ -n "${PHASE1_EVIDENCE:-}" ]; then
  base="$PHASE1_EVIDENCE"
else
  windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r' || true)"
  [ -n "$windows" ] || { echo "phase1.sh: not in WSL; set PHASE1_EVIDENCE to the evidence folder" >&2; exit 1; }
  base="$(wslpath "$windows")/geodispatch/evidence"
fi
evidence="$base/$(date -u +%F)/phase1-$(date -u +%Y%m%dT%H%MZ)"
results="$base/phase1-results/${head:0:12}"
mkdir -p "$results" "$evidence"
only=("$@")
wanted() {
  [ ${#only[@]} = 0 ] && return 0
  local p
  for p in "${only[@]}"; do [[ "$1" == "$p"* ]] && return 0; done
  return 1
}

mapfile -t lines < <(python3 bench/summarize_phase1.py --settings)
runs="$(python3 -c 'import sys; sys.path.insert(0, "bench"); import summarize_phase1 as s; print(s.RUNS)')"
failed=()
for run in $(seq "$runs"); do
  for line in "${lines[@]}"; do
    name="${line%% *}" rest="${line#* }"
    server_flags="${rest%% | *}" loadgen_flags="${rest#* | }"
    wanted "$name" || continue
    dest="$results/$name/run$run.json"
    if [ -f "$dest" ] && python3 bench/summarize_phase1.py --check "$dest" "$name" &&
      [ "$(python3 -c 'import json, sys; print(json.load(open(sys.argv[1]))["git_commit"])' "$dest")" = "$head" ]; then
      echo "phase1.sh: $name run $run: kept from before"
      continue
    fi
    avail="$(awk '/MemAvailable/ {print int($2 / 1024)}' /proc/meminfo)"
    if [ "$avail" -lt 3072 ]; then
      echo "phase1.sh: only $avail MiB of memory available, under 3 GB; stopping" >&2
      exit 1
    fi
    echo "phase1.sh: $name run $run ($(date -u +%H:%M:%S)): assignd $server_flags; assignload $loadgen_flags -seed $run"
    log="$evidence/$name-run$run.out"
    status=0
    # shellcheck disable=SC2086 # the flags are lists of words
    GEODISPATCH_EVIDENCE="$evidence" SERVER_FLAGS="$server_flags" \
      bash tools/assigntest.sh "phase1-$name-run$run" $loadgen_flags -seed "$run" > "$log" 2>&1 || status=$?
    result="$(sed -n 's/^result: //p' "$log")"
    if [ -z "$result" ]; then
      echo "phase1.sh: $name run $run left no result (exit status $status); see $log" >&2
      failed+=("$name run $run")
      continue
    fi
    mkdir -p "$results/$name"
    cp "$result" "$dest"
    if ! python3 bench/summarize_phase1.py --check "$dest" "$name"; then
      failed+=("$name run $run")
    fi
  done
done

if [ ${#only[@]} = 0 ]; then
  rm -rf bench/results/phase1
  mkdir -p bench/results/phase1
  cp -r "$results"/. bench/results/phase1/
  python3 bench/summarize_phase1.py bench/results/phase1 || true
fi
if [ ${#failed[@]} != 0 ]; then
  printf 'phase1.sh: did not count: %s\n' "${failed[@]}" >&2
  exit 1
fi
