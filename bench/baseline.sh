#!/usr/bin/env bash
# The Phase 0 baseline: every setting of the plan, three runs each, one at a time.
#
#   bash bench/baseline.sh [label-prefix...]
#
# With prefixes, only the settings whose names start with one of them run, and the results
# stay in the staging folder; a run without prefixes copies them all into the repo at the end.
#
# Resumable: a run whose result file is already in the staging folder (see below) is
# skipped, as long as it was built from a clean commit with the same code as this one
# (cmd/, internal/, api/, go.mod, go.sum, tools/loadtest.sh). Runs are taken in rounds (run 1 of every setting, then
# run 2, ...), so that a slow drift of the machine spreads over all settings alike.
#
# Every run is 70 s: a 10 s warm-up, then 60 s measured. The common settings: 10,000
# vehicles, updates in batches of 100, seed 1, at most 256 calls in flight per stream,
# evenly spaced arrivals. indexd runs on CPUs 0-3 (or 0-1, where the label says 2cpu) and
# the generator on CPUs 4-7.
#
# The result files go into the repo at the end, so that the charts can be drawn from
# them; until then they are kept in the evidence folder. The rest of each run (HDR log,
# server output, mutex profile, the script's output) stays in the evidence folder. Only 127.0.0.1 is used. Before each run, the script stops if
# less than 3 GB of memory is available.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
if [ -n "$(git status --porcelain)" ]; then
  # Go marks a build from a tree with any uncommitted or untracked file as "with
  # uncommitted changes". Results must come from a clean commit, so the tree must be clean.
  echo "baseline.sh: the tree is not clean (commit or remove what git status shows)" >&2
  exit 1
fi
head="$(git rev-parse HEAD)"
# BASELINE_EVIDENCE replaces the evidence folder, for the script's own tests.
if [ -n "${BASELINE_EVIDENCE:-}" ]; then
  base="$BASELINE_EVIDENCE"
else
  windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r')"
  base="$(wslpath "$windows")/geodispatch/evidence"
fi
evidence="$base/$(date -u +%F)/baseline"
# Results are kept outside the repo while the runs go on, so that the tree stays clean,
# and copied into bench/results/phase0 at the end, to be committed.
results="$base/baseline-results/phase0"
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
# The update rate in steps, with the headline queries, until the server can't keep up:
# 20,000 updates/s, doubling each step. The cap keeps the run bounded: at 40,960,000
# updates/s (409,600 calls/s) the generator's schedule alone takes about 230 MB.
step_cap=40960000

runs_of() { # runs_of <label>: how many runs a setting has
  case "$1" in overhead-4cpu-queries-noprof) echo 1 ;; *) echo 3 ;; esac
}

commit_of() { # commit_of <file>: the clean commit both programs of a result were built from
  python3 - "$1" <<'PY' 2>/dev/null
import json, re, sys
d = json.load(open(sys.argv[1]))
gen, srv = d["git_commit"], d["server"]["info"]["git_commit"]
# A build from a dirty tree, or with no commit at all, says so in its commit; both programs
# must name the same clean commit, and the server must have no fault injection.
ok = re.fullmatch(r"[0-9a-f]{40}", gen) and srv == gen and d["server"]["info"]["faults"].startswith("none")
print(gen if ok else "")
PY
}

reusable() { # reusable <file>: the file is a complete result from a commit with this code
  local commit
  commit="$(commit_of "$1")" || return 1
  [ -n "$commit" ] || return 1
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
  if [ -n "$(git status --porcelain)" ] || [ "$(git rev-parse HEAD)" != "$head" ]; then
    echo "baseline.sh: the tree changed during the runs; stopping (run again once it is clean)" >&2
    exit 1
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
    bash tools/loadtest.sh "$label-run$n" "${common[@]}" ${@//\{run\}/$n} > "$evidence/$label/run$n.txt" 2>&1 || status=$?
  local json
  json="$(ls "$tmp"/loadgen-*.json 2>/dev/null | head -1 || true)"
  if [ -z "$json" ]; then
    echo "baseline.sh: $label run $n left no result (exit $status); see $evidence/$label/run$n.txt" >&2
    rm -rf "$tmp"
    return 1
  fi
  if [ -z "$(commit_of "$json")" ]; then
    # The tree changed between the check above and the build: keep the run as evidence only.
    mv "$json" "$evidence/$label/run$n-not-clean.json"
    echo "baseline.sh: $label run $n was not built from one clean commit; stopping" >&2
    exit 1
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
for ((rate = 20000; rate <= step_cap; rate *= 2)); do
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
if [ "$rate" -gt "$step_cap" ] && [ ${#only[@]} = 0 ]; then
  echo "the server kept up at every step up to $step_cap updates/s"
fi
if [ ${#only[@]} -gt 0 ]; then
  echo "baseline.sh: done with the settings asked for; results stay in $results"
  exit 0
fi
mkdir -p "$root/bench/results/phase0"
cp -r "$results"/. "$root/bench/results/phase0/"
echo "baseline.sh: done; results copied into bench/results/phase0 (commit them before running again)"
