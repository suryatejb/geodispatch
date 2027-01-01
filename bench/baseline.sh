#!/usr/bin/env bash
# The Phase 0 baseline: every setting of the plan, three runs each, one at a time.
#
#   bash bench/baseline.sh [label-prefix...]
#
# With prefixes, only the settings whose names start with one of them run, and the results
# stay in the staging folder; a run without prefixes copies them all into the repo at the end.
#
# Resumable: a run whose result file is already in the staging folder (see below) is
# skipped, as long as bench/runcheck.py finds it was run with this setting's flags and built
# from one clean commit, in this commit's history, with the same code as this one (cmd/,
# internal/, api/, go.mod, go.sum, tools/loadtest.sh). A run that left no result is recorded
# as failed and not retried. The settings are taken in rounds (run 1 of every setting, then
# run 2, ...), so that a slow drift of the machine spreads over all settings alike; the
# update-rate steps come after them, three runs in a row each, because each step decides
# whether the next one runs.
#
# Every run is 70 s: a 10 s warm-up, then 60 s measured. The common settings: 10,000
# vehicles, updates in batches of 100, seed 1, at most 256 calls in flight per stream,
# evenly spaced arrivals. indexd runs on CPUs 0-3 (or 0-1, where the label says 2cpu) and
# the generator on CPUs 4-7.
#
# The result files go into the repo at the end, so that the charts can be drawn from
# them; until then they are kept in the evidence folder. The rest of each run (HDR log,
# server output, mutex profile, the script's output) stays in the evidence folder. Only
# 127.0.0.1 is used. Before each run, the script stops if less than 3 GB of memory is
# available.
set -euo pipefail
shopt -s nullglob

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
  windows="$(cmd.exe /c 'echo %LOCALAPPDATA%' 2>/dev/null | tr -d '\r' || true)"
  if [ -z "$windows" ]; then
    echo "baseline.sh: not in WSL; set BASELINE_EVIDENCE to the evidence folder" >&2
    exit 1
  fi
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

same_code() { # same_code <commit>: a commit in this one's history, with this code
  git merge-base --is-ancestor "$1" "$head" 2>/dev/null &&
    git diff --quiet "$1" "$head" -- cmd internal api go.mod go.sum tools/loadtest.sh
}

reusable() { # reusable <file> <server cpus> <indexd flags> <loadgen flags...>
  local commit
  commit="$(python3 bench/runcheck.py "$@" 2>/dev/null)" || return 1
  same_code "$commit"
}

labels=() # the settings this call ran or reused, the only ones copied into the repo
run_one() { # run_one <label> <run> <server cpus> <indexd flags> <loadgen flags...>
  local label=$1 n=$2 cpus=$3 sflags=$4 out="$results/$1/run$2.json" tmp avail
  shift 4
  local flags=("${common[@]}" "${@//\{run\}/$n}")
  [[ " ${labels[*]} " == *" $label "* ]] || labels+=("$label")
  if [ -f "$out" ] && reusable "$out" "$cpus" "$sflags" "${flags[@]}"; then
    echo "skip $label run $n (result already there)"
    return 0
  fi
  if [ -f "$out.failed" ] && same_code "$(head -1 "$out.failed")"; then
    echo "skip $label run $n (it failed before, and runs are not retried)"
    return 0
  fi
  if [ -n "$(git status --porcelain)" ] || [ "$(git rev-parse HEAD)" != "$head" ]; then
    echo "baseline.sh: the tree changed during the runs; stopping (run again once it is clean)" >&2
    exit 1
  fi
  # BASELINE_MEMINFO replaces /proc/meminfo, for the script's own tests.
  avail=$(awk '/MemAvailable/{print int($2/1024)}' "${BASELINE_MEMINFO:-/proc/meminfo}")
  if [ "$avail" -lt 3072 ]; then
    echo "baseline.sh: only $avail MB available, below 3 GB; stopping" >&2
    exit 1
  fi
  tmp="$(mktemp -d)"
  mkdir -p "$results/$label" "$evidence/$label"
  echo "$(date -u +%H:%M:%S) run $label $n: server CPUs $cpus, indexd '$sflags', loadgen ${*//\{run\}/$n}; $avail MB available"
  local status=0 json f
  SERVER_CPUS="$cpus" LOADGEN_CPUS=4-7 SERVER_FLAGS="$sflags" GEODISPATCH_EVIDENCE="$tmp" \
    /usr/bin/time -v -o "$evidence/$label/run$n.time" \
    bash tools/loadtest.sh "$label-run$n" "${flags[@]}" > "$evidence/$label/run$n.txt" 2>&1 || status=$?
  json=("$tmp"/loadgen-*.json)
  if [ ${#json[@]} = 0 ]; then
    # Recorded, with its commit, and counted as an invalid run; runs are not retried. The
    # file is copied into the repo, so its log is named relative to the evidence folder,
    # never by a local path.
    printf '%s\nno result, exit status %s; see %s in the evidence folder\n' "$head" "$status" "${evidence#"$base"/}/$label/run$n.txt" > "$out.failed"
    echo "baseline.sh: $label run $n left no result (exit $status); recorded as failed" >&2
  elif ! python3 bench/runcheck.py "${json[0]}" "$cpus" "$sflags" "${flags[@]}" > /dev/null; then
    # Built from a changed tree, or run with other settings: keep it as evidence only.
    mv "${json[0]}" "$evidence/$label/run$n-not-counted.json"
    echo "baseline.sh: $label run $n can't count (see above); stopping" >&2
    exit 1
  else
    mv "${json[0]}" "$out"
  fi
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
# A failed run (no result) counts as invalid.
print(sum(not json.load(open(f))["valid"] for f in glob.glob(sys.argv[1] + "/run*.json"))
      + len(glob.glob(sys.argv[1] + "/run*.json.failed")))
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
# Nothing that goes into the repo may name the local evidence folder. A failed-run file in
# the older format, which named its log by its absolute path, would; so it is refused
# here, before the repo's copy is touched.
for label in "${labels[@]}"; do
  if grep -rqF -- "$base" "$results/$label"; then
    echo "baseline.sh: a file of $label in the staging folder names the local evidence folder; nothing copied into the repo (rewrite its second line to name the log as <date>/baseline/<setting>/runN.txt in the evidence folder; do not delete it, or the run would be made again)" >&2
    exit 1
  fi
done
# Only this matrix's settings: a folder left in the staging area by an older matrix stays out.
rm -rf "$root/bench/results/phase0"
mkdir -p "$root/bench/results/phase0"
for label in "${labels[@]}"; do cp -r "$results/$label" "$root/bench/results/phase0/"; done
echo "baseline.sh: done; results copied into bench/results/phase0 (commit them before running again)"
