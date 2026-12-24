#!/usr/bin/env bash
# Tests of bench/baseline.sh, in a throwaway clone of the current commit, with a fake
# tools/loadtest.sh that writes a result at once, stamped the way a Go build of the tree
# would be. No server, no generator, no network.
#
#   bash bench/test_baseline.sh
#
# Needs git, python3 and GNU time (/usr/bin/time). Exits 1 if any case fails.
set -uo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
git clone -q "$repo" "$work/repo" || exit 1
cd "$work/repo" || exit 1
git checkout -q "$(git -C "$repo" rev-parse HEAD)" && git switch -q -c test || exit 1
commit() { git -c user.email=test@example.invalid -c user.name=test commit -q "$@"; }

cat > tools/loadtest.sh <<'FAKE'
#!/usr/bin/env bash
# Fake: records the flags it was given as cmd/loadgen and indexd would, at once.
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python3 - "$root" "$GEODISPATCH_EVIDENCE" "$SERVER_CPUS" "${SERVER_FLAGS:-}" "$@" <<'PY'
import json, os, subprocess, sys
root, out, cpus, sflags, label, flags = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4].split(), sys.argv[5], sys.argv[6:]
git = lambda *a: subprocess.run(["git", "-C", root, *a], capture_output=True, text=True).stdout.strip()
c = git("rev-parse", "HEAD") + (" (with uncommitted changes)" if git("status", "--porcelain") else "")
srv = c + (" (with uncommitted changes)" if os.environ.get("FAKE_SERVER_DIRTY") else "")
v, i, switches = {}, 0, set()
while i < len(flags):
    if i + 1 < len(flags) and not flags[i + 1].startswith("-"):
        v[flags[i]] = flags[i + 1]; i += 2
    else:
        switches.add(flags[i]); i += 1
s = dict(zip(sflags[::2], sflags[1::2]))
rate = float(v["-update-rate"])
fail_from = float(os.environ.get("FAKE_FAIL_FROM", "inf"))
# FAKE_FAIL_RUNS: which runs of a step at or above FAKE_FAIL_FROM are invalid (all, if unset).
n = label.rsplit("-run", 1)[1]
fails_here = rate >= fail_from and n in os.environ.get("FAKE_FAIL_RUNS", n).split()
if os.environ.get("FAKE_NO_RESULT_FROM") and rate >= float(os.environ["FAKE_NO_RESULT_FROM"]):
    sys.exit(1)
d = {"valid": not fails_here, "git_commit": c,
     "config": {"update_rate_per_sec": rate, "query_rate_per_sec": float(v["-query-rate"]), "k": int(v["-k"]),
                "seed": int(v["-seed"]), "arrivals": v.get("-arrivals", "even"), "duration": v["-duration"],
                "warmup": v["-warmup"], "vehicles": int(v["-vehicles"]), "batch_size": int(v["-batch"]),
                "max_in_flight_per_stream": int(v["-max-in-flight"])},
     "server": {"info": {"git_commit": srv, "faults": "none (built without faultinject)", "cpus": cpus,
                         "resolution": s.get("-resolution", "9"),
                         "mutex_profile_rate": s.get("-mutex-profile-rate", "0")}}}
if os.environ.get("FAKE_K") and label.startswith("k5-"):
    d["config"]["k"] = int(os.environ["FAKE_K"])
if "-mutex-profile" in switches:
    d["mutex_profile_file"] = "fake.pb.gz"
if os.environ.get("FAKE_NO_RESULT") and label == "k5-run1":
    sys.exit(1)
json.dump(d, open(os.path.join(out, "loadgen-fake.json"), "w"))
open(os.path.join(out, "fake.hlog"), "w").write("fake\n")
PY
status=$?
[ "${FAKE_TOUCH:-}" = 1 ] && touch "$root/stray"
[ "${FAKE_COMMIT:-}" = 1 ] && git -C "$root" -c user.email=test@example.invalid -c user.name=test commit -q --allow-empty -m moved
exit $status
FAKE
commit -am "fake loadtest"

ev="$work/evidence"
res="$ev/baseline-results/phase0"
fails=0
mkdir -p "$work/tmp"
run() { # run <name> [prefix...]: the script, output in $work/<name>.txt; prints its exit status
  local name=$1; shift
  # TMPDIR under $work too, so that every path a run can write is under $work.
  TMPDIR="$work/tmp" BASELINE_EVIDENCE=$ev timeout 300 bash bench/baseline.sh "$@" > "$work/$name.txt" 2>&1
  echo $?
}
verdict() { # verdict <description> <status>: after the expectations, as in `test ... && has ...; verdict "..." $?`
  if [ "$2" = 0 ]; then echo "ok: $1"; else echo "FAILED: $1"; fails=$((fails + 1)); fi
}
check() { # check <description> <command...>
  local what=$1; shift
  "$@"; verdict "$what" $?
}
has() { grep -q -- "$2" "$work/$1.txt"; }
count() { grep -c -- "$2" "$work/$1.txt"; }
# The prefix k5 also selects k50; the counts below are of k5 alone.
K5_RUN='^[0-9:]* run k5 [123]:'

s=$(run clean k5)
check "a clean tree: 3 runs of k5, exit 0 (exit $s)" test "$s" = 0 -a "$(count clean "$K5_RUN")" = 3
s=$(run resume k5)
check "resumed: all 3 skipped (exit $s)" test "$s" = 0 -a "$(count resume '^skip k5 run')" = 3

touch stray; s=$(run dirty-start k5); rm stray
test "$s" = 1 && has dirty-start "the tree is not clean"; verdict "an untracked file at the start: refused (exit $s)" $?

python3 - "$res/k5/run1.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1])); d["server"]["info"]["git_commit"] += " (with uncommitted changes)"
json.dump(d, open(sys.argv[1], "w"))
PY
s=$(run dirty-result k5)
test "$s" = 0 && has dirty-result "run k5 1:" && has dirty-result "skip k5 run 2"; verdict "a saved result with a dirty server: run again (exit $s)" $?

python3 - "$res/k5/run2.json" <<'PY'
import json, sys
d = json.load(open(sys.argv[1])); d["config"]["k"] = 10
json.dump(d, open(sys.argv[1], "w"))
PY
s=$(run other-setting k5)
test "$s" = 0 && has other-setting "run k5 2:" && has other-setting "skip k5 run 1"; verdict "a saved result run with other flags: run again (exit $s)" $?

echo "// changed" >> cmd/indexd/main.go
commit -am "code change"
s=$(run other-code k5)
check "results from a commit with other code: all run again (exit $s)" test "$s" = 0 -a "$(count other-code "$K5_RUN")" = 3
echo "x" >> bench/README.md
commit -am "docs change"
s=$(run docs-only k5)
check "results from a commit that changed only docs: all skipped (exit $s)" test "$s" = 0 -a "$(count docs-only '^skip k5 run')" = 3

# Same code, but on another branch: its commit is not in this one's history.
rm -rf "$res/k5"
git switch -q -c elsewhere && echo "y" >> bench/README.md && commit -am "elsewhere" || exit 1
s=$(run on-a-branch k5)
git switch -q test
s=$(run not-in-history k5)
check "results from a commit outside this history: run again (exit $s)" test "$s" = 0 -a "$(count not-in-history "$K5_RUN")" = 3

rm -rf "$res/k5"
s=$(FAKE_TOUCH=1 run touched k5); rm -f stray
test "$s" = 1 && has touched "the tree changed during the runs" && test "$(count touched "$K5_RUN")" = 1; verdict "the tree changed during the runs: stopped after 1 run (exit $s)" $?

rm -rf "$res/k5"
s=$(FAKE_COMMIT=1 run committed k5); git reset -q --hard HEAD~1
test "$s" = 1 && has committed "the tree changed during the runs"; verdict "a commit during the runs: stopped after 1 run (exit $s)" $?

rm -rf "$res/k5"
s=$(FAKE_SERVER_DIRTY=1 run dirty-build k5)
test "$s" = 1 && has dirty-build "k5 run 1 can.t count" && test ! -e "$res/k5/run1.json" && ls "$ev"/*/baseline/k5/run1-not-counted.json > /dev/null; verdict "a dirty build during a run: set aside, stopped (exit $s)" $?

rm -rf "$res/k5"
s=$(FAKE_K=7 run wrong-flags k5)
test "$s" = 1 && has wrong-flags "k is 7, not .5." && test ! -e "$res/k5/run1.json"; verdict "a run that recorded other flags: set aside, stopped (exit $s)" $?

rm -rf "$res/k5"
s=$(FAKE_NO_RESULT=1 run no-result k5)
test "$s" = 0 && test -f "$res/k5/run1.json.failed" && has no-result "recorded as failed" && test -f "$res/k5/run2.json" &&
  ! grep -qF "$work" "$res/k5/run1.json.failed" && [ "$(wc -l < "$res/k5/run1.json.failed")" = 2 ] &&
  sed -n 2p "$res/k5/run1.json.failed" | grep -qxE 'no result, exit status 1; see [0-9]{4}-[0-9]{2}-[0-9]{2}/baseline/k5/run1\.txt in the evidence folder'
verdict "a run that left no result: recorded as failed without a local path, the others go on (exit $s)" $?
s=$(run no-retry k5)
test "$s" = 0 && has no-retry "skip k5 run 1 (it failed before"; verdict "a failed run is not retried (exit $s)" $?

s=$(FAKE_FAIL_FROM=80000 run steps updates-)
test "$s" = 0 && has steps "updates-80000: 3 of 3 runs invalid" && ! has steps "run updates-160000"; verdict "the steps stop at the first step with 3 of 3 invalid (exit $s)" $?
rm -rf "$res"/updates-*
s=$(FAKE_FAIL_FROM=80000 FAKE_FAIL_RUNS="1 3" run steps-two updates-)
test "$s" = 0 && has steps-two "updates-80000: 2 of 3 runs invalid" && ! has steps-two "run updates-160000"; verdict "the steps stop at the first step with 2 of 3 invalid (exit $s)" $?
rm -rf "$res"/updates-*
s=$(FAKE_FAIL_FROM=80000 FAKE_FAIL_RUNS="2" run steps-one updates-)
test "$s" = 0 && has steps-one "updates-80000: 1 of 3 runs invalid" && has steps-one "run updates-160000 1:" && has steps-one "updates-40960000: 1 of 3 runs invalid" && ! has steps-one "run updates-81920000"; verdict "a step with 1 of 3 invalid goes on, up to the cap (exit $s)" $?
rm -rf "$res"/updates-*
s=$(FAKE_NO_RESULT_FROM=80000 run steps-failed updates-)
test "$s" = 0 && has steps-failed "updates-80000: 3 of 3 runs invalid" && ! has steps-failed "run updates-160000"; verdict "runs that left no result count as invalid in the steps (exit $s)" $?
rm -rf "$res"/updates-*

printf 'MemTotal:  8000000 kB\nMemAvailable:  3000000 kB\n' > "$work/meminfo"
s=$(BASELINE_MEMINFO="$work/meminfo" run low-memory k10)
test "$s" = 1 && has low-memory "below 3 GB; stopping" && ! has low-memory "run k10 1:"; verdict "under 3 GB available: stopped before the run (exit $s)" $?

# A failed-run file in the older format, naming its log by its absolute path: the whole
# run refuses to copy anything into the repo.
cp "$res/k5/run1.json.failed" "$work/run1.json.failed.new"
printf '%s\nno result, exit status 1; see %s\n' "$(head -1 "$work/run1.json.failed.new")" "$ev/2026-01-01/baseline/k5/run1.txt" > "$res/k5/run1.json.failed"
s=$(FAKE_FAIL_FROM=80000 run legacy)
test "$s" = 1 && has legacy "names the local evidence folder; nothing copied into the repo" && [ -z "$(git status --porcelain bench/results)" ]
verdict "a staged file naming the local evidence folder: nothing copied into the repo (exit $s)" $?
cp "$work/run1.json.failed.new" "$res/k5/run1.json.failed"

mkdir -p "$res/stale-setting" && echo '{}' > "$res/stale-setting/run1.json"
s=$(FAKE_FAIL_FROM=80000 run full)
test "$s" = 0 && test -f bench/results/phase0/k5/run1.json.failed && test -f bench/results/phase0/updates-80000/run3.json && test ! -e bench/results/phase0/stale-setting && test ! -e bench/results/phase0/updates-160000 &&
  ! grep -rqF "$work" bench/results/phase0
verdict "a full run copies this matrix's results only, with no local path in them (exit $s)" $?

echo "$fails failed"
[ "$fails" = 0 ]
