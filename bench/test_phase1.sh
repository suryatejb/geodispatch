#!/usr/bin/env bash
# Tests of bench/phase1.sh, in a throwaway clone of the current commit, with a fake
# tools/assigntest.sh that writes a result at once, stamped the way a Go build of the tree
# would be. No replica, no generator, no network.
#
#   bash bench/test_phase1.sh
#
# Needs git and python3. Exits 1 if any case fails.
set -uo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
git clone -q "$repo" "$work/repo" || exit 1
cd "$work/repo" || exit 1
git checkout -q "$(git -C "$repo" rev-parse HEAD)" && git switch -q -c test || exit 1
commit() { git -c user.email=test@example.invalid -c user.name=test commit -q "$@"; }

cat > tools/assigntest.sh <<'FAKE'
#!/usr/bin/env bash
# Fake: records the flags it was given as cmd/assignload and assignd would, at once.
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python3 - "$root" "$GEODISPATCH_EVIDENCE" "${SERVER_FLAGS:-}" "$@" <<'PY'
import json, os, subprocess, sys
root, out, sflags, label, flags = sys.argv[1], sys.argv[2], sys.argv[3].split(), sys.argv[4], sys.argv[5:]
c = subprocess.run(["git", "-C", root, "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
v = {flags[i]: flags[i + 1] for i in range(0, len(flags), 2)}
rate = float(v["-rate"])
if os.environ.get("FAKE_NO_RESULT") and label.startswith("phase1-" + os.environ["FAKE_NO_RESULT"] + "-"):
    sys.exit(1)
valid = not (os.environ.get("FAKE_INVALID") and label.startswith("phase1-" + os.environ["FAKE_INVALID"] + "-"))
d = {"valid": valid, "invalid_because": [] if valid else ["planted"], "git_commit": c,
     "config": {"assign_rate_per_sec": rate, "duration": v["-duration"], "warmup": v["-warmup"],
                "vehicles": int(v["-vehicles"]), "max_in_flight": int(v["-max-in-flight"]),
                "arrivals": v["-arrivals"], "seed": int(v["-seed"]), "note": "fake"},
     "server": {"info": {"server": "assignd", "git_commit": c, "faults": "none (built without faultinject)",
                         "batch": sflags[0].split("=")[1], "tick": "100ms", "election_ticks": "10",
                         "expire_every": "1s", "snapshot_every": "0", "keep_entries": "0"},
                "histograms": {"geodispatch_commit_duration_seconds": {"count": rate * 60, "p50": {"estimate_ms": 2.0}, "p99": {"estimate_ms": 9.0}}}},
     "assign": {"ok_replies_per_second": [int(rate)] * 70,
                "latency_from_scheduled": {"p50_ms": 3.0, "p99_ms": 10.0, "p99_9_ms": 12.0}}}
path = os.path.join(out, "assignload-fake-" + label + ".json")
json.dump(d, open(path, "w"))
print("result:", path)
PY
FAKE
commit -am "fake assigntest"

fails=0
run() { # run <name> [prefix...]: the script, output in $work/<name>.txt; prints its exit status
  local name=$1; shift
  PHASE1_EVIDENCE=$ev timeout 300 bash bench/phase1.sh "$@" > "$work/$name.txt" 2>&1
  echo $?
}
verdict() {
  if [ "$2" = 0 ]; then echo "ok: $1"; else echo "FAILED: $1"; fails=$((fails + 1)); cat "$work/$3.txt"; fi
}
staged() { find "$ev/phase1-results" -name 'run*.json' | wc -l; }

ev="$work/ev-prefix"
# A prefix: only those settings run, and nothing goes into the repo.
s=$(run prefix batch-on-500)
[ "$s" = 0 ] && [ "$(staged)" = 3 ] && [ ! -e bench/results/phase1/summary.json ]
verdict "a prefix runs only its setting, three times, and keeps the results out of the repo" $? prefix

# Run again: the three are kept, not run again.
s=$(run again batch-on-500)
[ "$s" = 0 ] && [ "$(grep -c 'kept from before' "$work/again.txt")" = 3 ]
verdict "a result that passes, from this commit, is kept" $? again

ev="$work/ev-whole"
# A whole run: every setting, three times, copied into the repo with its summary.
s=$(run whole)
[ "$s" = 0 ] && [ "$(staged)" = 24 ] && [ "$(find bench/results/phase1 -name 'run*.json' | wc -l)" = 24 ] &&
  python3 -c 'import json, sys; s = json.load(open(sys.argv[1])); sys.exit(0 if not s["problems"] and s["target"] is True else 1)' bench/results/phase1/summary.json
verdict "a whole run copies every result into the repo, and the summary finds no problem" $? whole
git checkout -q -- . && git clean -qfd bench/results

ev="$work/ev-invalid"
# A run that is invalid does not count; the script says so and fails.
s=$(FAKE_INVALID=batch-off-250 run invalid batch-off-250)
[ "$s" = 1 ] && grep -q 'the run is invalid' "$work/invalid.txt" && grep -q 'did not count: batch-off-250 run 1' "$work/invalid.txt"
verdict "an invalid run does not count" $? invalid

# Run again, now valid: the three that did not count are run again, not kept.
s=$(run invalid-again batch-off-250)
[ "$s" = 0 ] && ! grep -q 'kept from before' "$work/invalid-again.txt"
verdict "a result that did not count is run again" $? invalid-again

ev="$work/ev-none"
# A run that leaves no result fails the script, and is not retried.
s=$(FAKE_NO_RESULT=batch-on-2000 run none batch-on-2000)
[ "$s" = 1 ] && [ "$(grep -c 'left no result' "$work/none.txt")" = 3 ]
verdict "a run that leaves no result is recorded as failed" $? none

ev="$work/ev-dirty"
# A tree that isn't clean is refused before any run.
touch stray
s=$(run dirty batch-on-250)
[ "$s" = 1 ] && grep -q 'the tree is not clean' "$work/dirty.txt"
verdict "a tree that isn't clean is refused" $? dirty
rm -f stray

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
