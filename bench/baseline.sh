#!/usr/bin/env bash
# The Phase 0 baseline: every setting of the plan, three runs each, one at a time.
#
#   bash bench/baseline.sh [label-prefix...]
#
# With prefixes, only the settings whose names start with one of them run.
#
# Resumable: a run whose result file is already in bench/results/phase0/<label>/ is
# skipped, as long as it was built from a clean commit with the same code as this one
# (cmd/, internal/, api/, go.mod, go.sum, tools/loadtest.sh). The binaries are built from
# a fresh worktree of the current commit. Runs are taken in rounds (run 1 of every setting, then
# run 2, ...), so that a slow drift of the machine spreads over all settings alike.
#
# Every run is 70 s: a 10 s warm-up, then 60 s measured. The common settings: 10,000
# vehicles, updates in batches of 100, seed 1, at most 256 calls in flight per stream,
# evenly spaced arrivals. indexd runs on CPUs 0-3 (or 0-1, where the label says 2cpu) and
# the generator on CPUs 4-7.
#
# The result files go into the repo, so that the charts can be drawn from them. The rest
# of each run (HDR log, server output, mutex profile, the script's output) goes to the
# evidence folder outside it. Only 127.0.0.1 is used. Before each run, the script stops if
# less than 3 GB of memory is available.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
results="$root/bench/results/phase0"
if [ -n "$(git status --porcelain -- cmd internal api go.mod go.sum tools/loadtest.sh)" ]; then
  echo "baseline.sh: uncommitted changes in the code; results must come from a commit" >&2
  exit 1
fi
head="$(git rev-parse HEAD)"
# Build and run from a fresh checkout of the commit. In this tree the result files are
# untracked until committed, and Go marks a build from a tree with untracked files as
# "with uncommitted changes", so every run after the first would carry that label.
work="$(mktemp -d)"
git worktree add -q --detach "$work/src" "$head"
trap 'git worktree remove --force "$work/src"; rm -rf "$work"' EXIT
windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r')"
evidence="$(wslpath "$windows")/geodispatch/evidence/$(date -u +%F)/baseline"
mkdir -p "$results" "$evidence"
only=("$@")
wanted() { # wanted <label>: no prefixes given, or the label starts with one of them
  [ ${#only[@]} = 0 ] && return 0
  local p
  for p in "${only[@]}"; do [[ "$1" == "$p"* ]] && return 0; done
  return 1
}

common=(-duration 70s -warmup 10s -vehicles 10000 -batch 100 -max-in-flight 256)
headline=(-update-rate 10000 -query-rate 2000 -k 10)

# label | server CPUs | indexd flags | loadgen flags. {run} becomes the run number.
settings=(
  # Profiling overhead and the lock rule (mutex profile on, except where it says noprof).
  "lock-2cpu-queries|0-1|-mutex-profile-rate 1|${headline[*]} -seed 1 -mutex-profile"
  "overhead-2cpu-queries-noprof|0-1||${headline[*]} -seed 1"
  "lock-2cpu-noqueries|0-1|-mutex-profile-rate 1|-update-rate 10000 -query-rate 0 -k 10 -seed 1 -mutex-profile"
  "lock-4cpu-queries|0-3|-mutex-profile-rate 1|${headline[*]} -seed 1 -mutex-profile"
  "overhead-4cpu-queries-noprof|0-3||${headline[*]} -seed 1"
  "lock-4cpu-noqueries|0-3|-mutex-profile-rate 1|-update-rate 10000 -query-rate 0 -k 10 -seed 1 -mutex-profile"
  # Query latency at different k, at the headline rates.
  "k1|0-3||-update-rate 10000 -query-rate 2000 -k 1 -seed 1"
  "k5|0-3||-update-rate 10000 -query-rate 2000 -k 5 -seed 1"
  "k10|0-3||${headline[*]} -seed 1"
  "k50|0-3||-update-rate 10000 -query-rate 2000 -k 50 -seed 1"
  # Queries alone, and random arrivals (each run with its own seed).
  "noupdates-k10|0-3||-update-rate 0 -query-rate 2000 -k 10 -seed 1"
  "poisson-k10|0-3||${headline[*]} -arrivals poisson -seed {run}"
  # Other index resolutions (9 is the default, in k10).
  "res8-k10|0-3|-resolution 8|${headline[*]} -seed 1"
  "res10-k10|0-3|-resolution 10|${headline[*]} -seed 1"
)
# The update rate in steps, with the headline queries, until the server can't keep up.
steps=(20000 40000 80000 160000 320000 640000 1280000)

runs_of() { # runs_of <label>: how many runs a setting has
  case "$1" in overhead-4cpu-queries-noprof) echo 1 ;; *) echo 3 ;; esac
}

reusable() { # reusable <file>: the file is a complete result from a commit with this code
  local commit
  commit="$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["git_commit"])' "$1" 2>/dev/null)" || return 1
  case "$commit" in *uncommitted*|unknown|"") return 1 ;; esac
  git cat-file -e "$commit^{commit}" 2>/dev/null || return 1
  git diff --quiet "$commit" "$head" -- cmd internal api go.mod go.sum tools/loadtest.sh
}

run_one() { # run_one <label> <run> <server cpus> <indexd flags> <loadgen flags...>
  local label=$1 n=$2 cpus=$3 sflags=$4 out="$results/$1/run$2.json" tmp avail
  shift 4
  if [ -f "$out" ] && reusable "$out"; then
    echo "skip $label run $n (result already there)"
    return 0
  fi
  avail=$(awk '/MemAvailable/{print int($2/1024)}' /proc/meminfo)
  if [ "$avail" -lt 3072 ]; then
    echo "baseline.sh: only $avail MB available, below 3 GB; stopping" >&2
    exit 1
  fi
  tmp="$(mktemp -d)"
  mkdir -p "$results/$label" "$evidence/$label"
  echo "$(date -u +%H:%M:%S) run $label $n: server CPUs $cpus, indexd '$sflags', loadgen ${*//\{run\}/$n}; $avail MB available"
  local status=0
  # shellcheck disable=SC2068 # the flags are words
  SERVER_CPUS="$cpus" LOADGEN_CPUS=4-7 SERVER_FLAGS="$sflags" GEODISPATCH_EVIDENCE="$tmp" \
    /usr/bin/time -v -o "$evidence/$label/run$n.time" \
    bash "$work/src/tools/loadtest.sh" "$label-run$n" "${common[@]}" ${@//\{run\}/$n} > "$evidence/$label/run$n.txt" 2>&1 || status=$?
  local json
  json="$(ls "$tmp"/loadgen-*.json 2>/dev/null | head -1 || true)"
  if [ -z "$json" ]; then
    echo "baseline.sh: $label run $n left no result (exit $status); see $evidence/$label/run$n.txt" >&2
    rm -rf "$tmp"
    return 1
  fi
  mv "$json" "$out"
  for f in "$tmp"/*; do mv "$f" "$evidence/$label/run$n-${f##*/}"; done
  rmdir "$tmp"
  echo "  exit $status, peak RSS $(awk -F': ' '/Maximum resident/{printf "%.0f MB", $2/1024}' "$evidence/$label/run$n.time")"
}

for n in 1 2 3; do
  for s in "${settings[@]}"; do
    IFS='|' read -r label cpus sflags lflags <<< "$s"
    wanted "$label" || continue
    [ "$n" -le "$(runs_of "$label")" ] || continue
    # shellcheck disable=SC2086 # the flags are words
    run_one "$label" "$n" "$cpus" "$sflags" $lflags
  done
done

# The steps go up until a step's median run is invalid: then the server (or, if its lag
# says so, the generator) no longer keeps up, and higher steps are not run.
for rate in "${steps[@]}"; do
  label="updates-$rate"
  wanted "$label" || continue
  for n in 1 2 3; do
    run_one "$label" "$n" 0-3 "" -update-rate "$rate" -query-rate 2000 -k 10 -seed 1
  done
  invalid=$(python3 - "$results/$label" <<'PY'
import glob, json, sys
print(sum(not json.load(open(f))["valid"] for f in glob.glob(sys.argv[1] + "/run*.json")))
PY
)
  echo "$label: $invalid of 3 runs invalid"
  if [ "$invalid" -ge 2 ]; then
    echo "the server no longer keeps up at $rate updates/s; no higher steps"
    break
  fi
done
echo "baseline.sh: done"
