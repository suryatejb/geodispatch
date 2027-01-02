#!/usr/bin/env bash
# Tests of bench/phase1.sh, in a throwaway clone of the current commit, with a fake
# tools/assigntest.sh that writes a result at once, stamped the way a Go build of the tree
# would be, and a cmd.exe first on PATH that answers nothing, so that no case, even with a
# fault planted in the script, can find the real evidence folder (it stops at "not in
# WSL"). No replica, no generator, no network.
#
#   bash bench/test_phase1.sh
#
# Needs git and python3. Exits 1 if any case fails.
set -uo pipefail
# These do not reach a case from the caller's shell: the script's hooks (a case without
# PHASE1_EVIDENCE must find no evidence folder), the Go settings it refuses or records,
# the caller's go env file (GOENV is an empty file of the tests' own), and the fakes'
# switches. The rest of the caller's environment (PATH, HOME and GOTOOLCHAIN among it)
# does.
unset PHASE1_EVIDENCE PHASE1_MEMINFO GOFLAGS GOWORK GOEXPERIMENT CGO_ENABLED GODEBUG GOMAXPROCS GOGC GOMEMLIMIT GOAMD64 GOFIPS140 GOARCH GOOS
for v in "${!FAKE_@}"; do unset "$v"; done

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
: > "$work/go.env" && export GOENV="$work/go.env"
git clone -q "$repo" "$work/repo" || exit 1
cd "$work/repo" || exit 1
git checkout -q "$(git -C "$repo" rev-parse HEAD)" && git switch -q -c test || exit 1
commit() { git -c user.email=test@example.invalid -c user.name=test commit -q "$@"; }

cat > tools/assigntest.sh <<'FAKE'
#!/usr/bin/env bash
# Fake: records the flags and placement it was given as cmd/assignload and assignd would,
# at once. FAKE_* pick, by setting-name prefix, a run that leaves no result, an invalid
# one, one whose script fails after its result, one built from another commit, and one
# that leaves a stray file in the tree, and one that commits in it, one that says it ran
# on another machine, and one that sleeps (its PID in FAKE_PIDFILE); FAKE_KILL_RUNNER
# kills bench/phase1.sh itself. FAKE_GOENV_W changes the Go set-up (go env -w, in GOENV)
# during a run, before any other FAKE_ switch the Python part handles (FAKE_NO_RESULT
# among them): to FAKE_GOENV_W_VALUE, by default
# GOFLAGS=-buildvcs=true, a set-up that is not refused.
if [ -n "${FAKE_KILL_RUNNER:-}" ] && [[ "$1" == "phase1-$FAKE_KILL_RUNNER-"* ]]; then
  kill -9 "$PPID"
  exit 1
fi
if [ -n "${FAKE_SLEEP:-}" ] && [[ "$1" == "phase1-$FAKE_SLEEP-"* ]]; then
  echo $$ > "$FAKE_PIDFILE"
  exec sleep 60
fi
if [ "${GOWORK:-}" != off ]; then
  echo "fake assigntest.sh: GOWORK is '${GOWORK:-}', not off" >&2
  exit 1
fi
if [ -n "${ASSIGNTEST_BIN_DIR:-}" ]; then
  echo "fake assigntest.sh: ASSIGNTEST_BIN_DIR reached me" >&2
  exit 1
fi
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
python3 - "$root" "$GEODISPATCH_EVIDENCE" "${SERVER_FLAGS:-}" "$@" <<'PY'
import json, os, subprocess, sys
root, out, sflags, label, flags = sys.argv[1], sys.argv[2], sys.argv[3].split(), sys.argv[4], sys.argv[5:]
def picked(var):
    return os.environ.get(var) and label.startswith("phase1-" + os.environ[var] + "-")
c = subprocess.run(["git", "-C", root, "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
v = {flags[i]: flags[i + 1] for i in range(0, len(flags), 2)}
rate = float(v["-rate"])
if picked("FAKE_GOENV_W"):
    subprocess.run(["go", "env", "-w", os.environ.get("FAKE_GOENV_W_VALUE", "GOFLAGS=-buildvcs=true")], check=True)
if picked("FAKE_NO_RESULT"):
    sys.exit(1)
if picked("FAKE_DIRTY"):
    open(os.path.join(root, "stray"), "w").close()
if picked("FAKE_COMMIT_DURING"):
    subprocess.run(["git", "-C", root, "-c", "user.email=test@example.invalid", "-c", "user.name=test",
                    "commit", "-q", "--allow-empty", "-m", "during"], check=True)
if picked("FAKE_OTHER_COMMIT"):
    c = "f" * 40
valid = not picked("FAKE_INVALID")
machine = "fake2" if picked("FAKE_MACHINE") else "fake"
cpus = os.environ.get("REPLICA_CPUS", "unset").split()
d = {"valid": valid, "invalid_because": [] if valid else ["planted"], "git_commit": c,
     "cpu_affinity": os.environ.get("LOADGEN_CPUS", "unset"),
     "config": {"assign_rate_per_sec": rate, "duration": v["-duration"], "warmup": v["-warmup"],
                "vehicles": int(v["-vehicles"]), "max_in_flight": int(v["-max-in-flight"]),
                "arrivals": v["-arrivals"], "seed": int(v["-seed"]),
                "note": "fake replicas; replica data directories on ext4 (findmnt); " + machine + "; leader: replica 1; extra"},
     "server": {"info": {"server": "assignd", "git_commit": c, "faults": "none (built without faultinject)",
                         "batch": sflags[0].split("=")[1], "tick": "100ms", "election_ticks": "10",
                         "expire_every": "1s", "snapshot_every": "0", "keep_entries": "0",
                         "cpus": cpus[0] if cpus else "unset", "gomaxprocs": "2"},
                "gauges": {"geodispatch_raft_is_leader": {"start": 1, "end": 1}},
                "histograms": {"geodispatch_commit_duration_seconds": {"count": rate * 60, "p50": {"estimate_ms": 2.0}, "p99": {"estimate_ms": 9.0}}}},
     "assign": {"ok_replies_per_second": [int(rate)] * 70,
                "latency_from_scheduled": {"count": int(rate * 60), "p50_ms": 3.0, "p99_ms": 10.0, "p99_9_ms": 12.0},
                "errors": {}, "censored": 0}}
path = os.path.join(out, "assignload-fake-" + label + ".json")
json.dump(d, open(path, "w"))
print("result:", path)
sys.exit(1 if picked("FAKE_EXIT") else 3 if not valid else 0)
PY
FAKE
# The cases start from no committed results, as before the first measurement: a trial must
# leave the folder absent, and a whole call fills it from nothing. Only this throwaway
# clone drops the committed measurement.
git rm -rq --ignore-unmatch bench/results/phase1
commit -am "fake assigntest"
# The fake commit stands for main: phase1.sh measures only a HEAD that origin/main contains.
git update-ref refs/remotes/origin/main HEAD
fake="$(git rev-parse HEAD)"

mkdir -p "$work/bin"
printf '#!/usr/bin/env bash\n# Fake cmd.exe: answers nothing, as outside WSL.\nexit 0\n' > "$work/bin/cmd.exe"
chmod +x "$work/bin/cmd.exe"
export PATH="$work/bin:$PATH"

fails=0
run() { # run <name> [prefix...]: the script, output in $work/<name>.txt; prints its exit status
  local name=$1; shift
  PHASE1_EVIDENCE=$ev timeout 300 bash bench/phase1.sh "$@" > "$work/$name.txt" 2>&1
  echo $?
}
verdict() {
  if [ "$2" = 0 ]; then echo "ok: $1"; else echo "FAILED: $1"; fails=$((fails + 1)); cat "$work/$3.txt"; fi
}
staged() { find "$ev/${1:-phase1-trials}" -name 'run*.json' 2>/dev/null | wc -l; }
ran() { grep -c '^phase1.sh: .* run [0-9] (' "$work/$1.txt"; }

ev="$work/ev-prefix"
# A prefix: only those settings run, and nothing goes into the repo.
s=$(run prefix batch-on-500)
[ "$s" = 0 ] && [ "$(staged)" = 3 ] && [ ! -e bench/results/phase1/summary.json ] &&
  [ "$(cat "$ev"/phase1-trials/*/batch-on-500/run1.status)" = "exit 0" ]
verdict "a prefix runs only its setting, three times, records each exit, and keeps the results out of the repo" $? prefix

# Run again: the three are kept, not run again.
s=$(run again batch-on-500)
[ "$s" = 0 ] && [ "$(grep -c 'recorded before (exit 0); not run again' "$work/again.txt")" = 3 ] && [ "$(ran again)" = 0 ]
verdict "a run recorded before is kept, not run again" $? again

ev="$work/ev-whole"
# A trial first: its three runs are kept apart, and the whole run below makes every run
# itself, in rounds.
s=$(run trial batch-on-500)
[ "$s" = 0 ] && [ "$(staged)" = 3 ] && [ "$(staged phase1-results)" = 0 ]
verdict "a trial's runs go to the trials folder, not the records" $? trial
# A whole run: every setting, three times, copied into the repo with its summary.
s=$(run whole)
[ "$s" = 0 ] && [ "$(staged phase1-results)" = 24 ] && [ "$(ran whole)" = 24 ] && [ "$(staged)" = 3 ] && [ "$(find bench/results/phase1 -name 'run*.json' | wc -l)" = 24 ] &&
  [ "$(find bench/results/phase1 -name 'run*.status' | wc -l)" = 24 ] && ! grep -rqF "$work" bench/results/phase1 &&
  [ "$(sed 's/.*, from //' bench/results/phase1/*/run*.memory | sort | uniq -c | sed 's/^ *//')" = "24 /proc/meminfo" ] &&
  grep -q "^| ${fake:0:12} (reported here) | [0-9T:Z-]* | 24 of 24 | met |$" bench/results/phase1/attempts.md &&
  grep -q 'recorded in a folder set by PHASE1_EVIDENCE' bench/results/phase1/attempts.md &&
  grep -q '^Evidence folder: one set by PHASE1_EVIDENCE, for the script.s tests: these runs are not a measurement' bench/results/phase1/summary.md &&
  grep -q '^Go: go version go' bench/results/phase1/summary.md &&
  python3 -c 'import json, sys; s = json.load(open(sys.argv[1])); sys.exit(0 if not s["problems"] and s["target"] is True and s["highest_rate"] == {"on": 2000, "off": 2000} else 1)' bench/results/phase1/summary.json &&
  [ "$(grep -o ' run [0-9] (' "$work/whole.txt" | head -8 | sort -u)" = " run 1 (" ] &&
  [ "$(grep -o ' run [0-9] (' "$work/whole.txt" | sed -n '9,16p' | sort -u)" = " run 2 (" ]
verdict "a whole run takes the settings in rounds, copies every result and status into the repo, and the summary finds no problem" $? whole
git checkout -q -- . && git clean -qfd bench/results
# A second whole call at the same commit: every run is in the records, so none is run again.
s=$(run whole-again)
[ "$s" = 0 ] && [ "$(ran whole-again)" = 0 ] && [ "$(grep -c 'recorded before (exit 0); not run again' "$work/whole-again.txt")" = 24 ]
verdict "a whole call runs none again of the runs a whole call recorded before" $? whole-again
git checkout -q -- . && git clean -qfd bench/results
# A whole call at a second commit: its attempts.md lists both attempts, in the order they
# started, the second marked as the one reported.
commit --allow-empty -m "a second attempt" && git update-ref refs/remotes/origin/main HEAD
sleep 1 # so that the second attempt starts a second later
s=$(run whole-2)
a=bench/results/phase1/attempts.md
[ "$s" = 0 ] && [ "$(grep -c '^| [0-9a-f]\{12\}' "$a")" = 2 ] &&
  grep -q "^| ${fake:0:12} | [0-9T:Z-]* | 24 of 24 | met |$" "$a" &&
  grep -q "^| $(git rev-parse HEAD | cut -c1-12) (reported here) | [0-9T:Z-]* | 24 of 24 | met |$" "$a" &&
  [ "$(grep -n "^| ${fake:0:12} " "$a" | cut -d: -f1)" -lt "$(grep -n "(reported here)" "$a" | cut -d: -f1)" ]
verdict "every attempt, one line per commit, is listed in the order they started, the reported one marked" $? whole-2
git checkout -q -- . && git clean -qfd bench/results && git reset -q --hard "$fake" && git update-ref refs/remotes/origin/main "$fake"

ev="$work/ev-whole-cut"
# A whole call that was cut off left "started; did not finish" in the records: the next
# whole call does not run that run again, and it does not count.
mkdir -p "$ev/phase1-results/$(git rev-parse HEAD | cut -c1-12)/batch-on-250"
echo "started; did not finish" > "$ev/phase1-results/$(git rev-parse HEAD | cut -c1-12)/batch-on-250/run1.status"
s=$(run whole-cut)
[ "$s" = 1 ] && [ "$(ran whole-cut)" = 23 ] && grep -q 'batch-on-250 run 1: recorded before (started; did not finish); not run again' "$work/whole-cut.txt" &&
  grep -q 'did not count: batch-on-250 run 1' "$work/whole-cut.txt"
verdict "a whole call does not run again a run that a cut-off whole call left in the records" $? whole-cut
git checkout -q -- . && git clean -qfd bench/results

ev="$work/ev-invalid"
# A run that is invalid does not count; the script says so and fails.
s=$(FAKE_INVALID=batch-off-250 run invalid batch-off-250)
[ "$s" = 1 ] && grep -q 'the run is invalid' "$work/invalid.txt" && grep -q 'did not count: batch-off-250 run 1' "$work/invalid.txt"
verdict "an invalid run does not count" $? invalid

# Run again, now with nothing planted: the three that did not count are not run again,
# and still do not count.
s=$(run invalid-again batch-off-250)
[ "$s" = 1 ] && [ "$(ran invalid-again)" = 0 ] && [ "$(grep -c 'recorded before (exit 3); not run again' "$work/invalid-again.txt")" = 3 ] &&
  grep -q 'did not count: batch-off-250 run 3' "$work/invalid-again.txt"
verdict "a run that did not count is not run again" $? invalid-again

ev="$work/ev-none"
# A run that leaves no result fails the script, and is not retried.
s=$(FAKE_NO_RESULT=batch-on-2000 run none batch-on-2000)
[ "$s" = 1 ] && [ "$(grep -c 'left no result' "$work/none.txt")" = 3 ] && ! grep -rqF "$work" "$ev/phase1-trials" &&
  grep -q 'see [0-9-]*/phase1-[0-9TZ]*/batch-on-2000-run1.out in the evidence folder' "$ev"/phase1-trials/*/batch-on-2000/run1.status
verdict "a run that leaves no result is recorded as failed, without a local path" $? none
s=$(run none-again batch-on-2000)
[ "$s" = 1 ] && [ "$(ran none-again)" = 0 ] && [ "$(grep -c 'recorded before (exit 1, no result' "$work/none-again.txt")" = 3 ]
verdict "a run that left no result is not run again" $? none-again

ev="$work/ev-exit"
# A result from a script that then failed (a replica stopped, or did not stop cleanly)
# does not count, though the result itself is valid.
s=$(FAKE_EXIT=batch-on-1000 run exit batch-on-1000)
[ "$s" = 1 ] && grep -q 'tools/assigntest.sh did not end cleanly: exit 1' "$work/exit.txt" &&
  grep -q 'did not count: batch-on-1000 run 3' "$work/exit.txt"
verdict "a valid result from a script that failed does not count" $? exit

ev="$work/ev-cut"
# A run cut off before its end (runN.status still says it started) is not run again.
mkdir -p "$ev/phase1-trials/$(git rev-parse HEAD | cut -c1-12)/batch-on-250"
echo "started; did not finish" > "$ev/phase1-trials/$(git rev-parse HEAD | cut -c1-12)/batch-on-250/run1.status"
s=$(run cut batch-on-250)
[ "$s" = 1 ] && [ "$(ran cut)" = 2 ] && grep -q 'did not count: batch-on-250 run 1' "$work/cut.txt"
verdict "a run that was cut off is not run again, and does not count" $? cut

ev="$work/ev-killed"
# The runner killed during a run: that run stays recorded as cut off, and is not run again.
s=$(FAKE_KILL_RUNNER=batch-on-250 run killed batch-on-250)
[ "$s" = 137 ] && s=$(run killed-again batch-on-250) && [ "$s" = 1 ] && [ "$(ran killed-again)" = 2 ] &&
  grep -q 'batch-on-250 run 1: recorded before (started; did not finish); not run again' "$work/killed-again.txt"
verdict "a run whose runner was killed is not run again, and does not count" $? killed-again

ev="$work/ev-memory"
# Under 3 GB available: stop before the run.
printf 'MemTotal: 16000000 kB\nMemAvailable: 2000000 kB\n' > "$work/meminfo"
s=$(PHASE1_MEMINFO="$work/meminfo" run memory batch-on-250)
[ "$s" = 1 ] && grep -q 'under 3 GB; stopping' "$work/memory.txt" && [ "$(ran memory)" = 0 ] && [ -z "$(ls "$ev/phase1-trials" 2>/dev/null)" ]
verdict "too little memory stops the script before a run, and leaves no attempt" $? memory

ev="$work/ev-memory-test"
# A memory figure from the tests' hook: the runs are made, and none counts.
printf 'MemTotal: 16000000 kB\nMemAvailable: 8000000 kB\n' > "$work/meminfo-big"
s=$(PHASE1_MEMINFO="$work/meminfo-big" run memory-test batch-on-250)
[ "$s" = 1 ] && [ "$(ran memory-test)" = 3 ] && [ "$(grep -c 'the memory figure before the run is not from /proc/meminfo' "$work/memory-test.txt")" = 3 ]
verdict "runs whose memory figure came from the tests' hook do not count" $? memory-test

# The memory hook left set in a shell, without PHASE1_EVIDENCE: refused before anything runs.
PHASE1_MEMINFO="$work/meminfo" timeout 300 bash bench/phase1.sh batch-on-250 > "$work/hooks.txt" 2>&1; s=$?
[ "$s" = 1 ] && grep -q 'PHASE1_MEMINFO is for the script.s tests, with PHASE1_EVIDENCE' "$work/hooks.txt" && [ "$(ran hooks)" = 0 ]
verdict "the memory hook without PHASE1_EVIDENCE is refused" $? hooks

# Without PHASE1_EVIDENCE, outside WSL (cmd.exe answers nothing): it stops before it writes anything.
timeout 300 bash bench/phase1.sh batch-on-250 > "$work/nowsl.txt" 2>&1; s=$?
[ "$s" = 1 ] && grep -q 'not in WSL; a measurement runs in WSL' "$work/nowsl.txt" && [ "$(ran nowsl)" = 0 ]
verdict "without PHASE1_EVIDENCE outside WSL, no run is made" $? nowsl

ev="$work/ev-dirty"
# A tree that isn't clean is refused before any run.
touch stray
s=$(run dirty batch-on-250)
[ "$s" = 1 ] && grep -q 'the tree is not clean' "$work/dirty.txt"
verdict "a tree that isn't clean is refused" $? dirty
rm -f stray

ev="$work/ev-changed"
# A tree that changes during the runs stops them before the next one.
s=$(FAKE_DIRTY=batch-on-250 run changed batch-on-250)
[ "$s" = 1 ] && grep -q 'the tree changed during the runs: it is not clean' "$work/changed.txt" && [ "$(ran changed)" = 1 ]
verdict "a tree that changes during the runs stops them" $? changed
rm -f stray

ev="$work/ev-moved"
# A commit made during the runs stops them before the next one.
s=$(FAKE_COMMIT_DURING=batch-on-250 run moved batch-on-250)
[ "$s" = 1 ] && grep -q 'HEAD moved during the runs' "$work/moved.txt" && [ "$(ran moved)" = 1 ]
verdict "a HEAD that moves during the runs stops them" $? moved
git reset -q --hard "$fake"

ev="$work/ev-branch"
# A commit that origin/main does not contain is refused before any run.
commit --allow-empty -m "not on main"
s=$(run branch batch-on-250)
[ "$s" = 1 ] && grep -q 'HEAD is not on origin/main' "$work/branch.txt" && [ "$(ran branch)" = 0 ]
verdict "a commit that is not on main is refused" $? branch
git reset -q --hard "$fake"

ev="$work/ev-lock"
# A second call beside a running one is refused, whatever commit the first runs.
mkdir -p "$ev"
exec 8> "$ev/phase1.lock"
flock -n 8
s=$(run lock batch-on-250)
exec 8>&-
[ "$s" = 1 ] && grep -q 'another call is running' "$work/lock.txt" && [ "$(ran lock)" = 0 ] && [ ! -e "$ev/phase1-trials" ]
verdict "a second call beside a running one is refused, and leaves no attempt" $? lock

ev="$work/ev-bindir"
# Prebuilt binaries are for tools/test_assigntest.sh only: phase1.sh does not pass them on.
s=$(ASSIGNTEST_BIN_DIR=/nonexistent run bindir batch-on-250)
[ "$s" = 0 ] && ! grep -q 'reached me' "$ev"/*/phase1-*/*.out
verdict "ASSIGNTEST_BIN_DIR does not reach the runs" $? bindir

ev="$work/ev-noprefix"
# A prefix that names no setting is refused.
s=$(run noprefix batch-sideways)
[ "$s" = 1 ] && grep -q 'no setting starts with: batch-sideways' "$work/noprefix.txt"
verdict "a prefix that names no setting is refused" $? noprefix

ev="$work/ev-other"
# A result built from another commit stops the runs, and does not count.
s=$(FAKE_OTHER_COMMIT=batch-on-250 run other batch-on-250)
[ "$s" = 1 ] && grep -q 'was built from f\{40\}, not' "$work/other.txt" &&
  ! python3 bench/summarize_phase1.py --check "$(find "$ev/phase1-trials" -name run1.json)" batch-on-250 2>/dev/null
verdict "a result built from another commit stops the runs and does not count" $? other

ev="$work/ev-settings"
# A change to the settings that the script does not expect (here a fifth rate, so ten
# settings) is refused before any run.
sed -i 's/^RATES = (250, 500, 1000, 2000)$/RATES = (250, 500, 1000, 2000, 4000)/' bench/summarize_phase1.py &&
  commit -qam "ten settings" && git update-ref refs/remotes/origin/main HEAD
s=$(run settings)
[ "$s" = 1 ] && grep -q 'expected 8 settings, got 10' "$work/settings.txt" && [ "$(ran settings)" = 0 ]
verdict "settings other than the eight expected are refused" $? settings
git reset -q --hard "$fake" && git update-ref refs/remotes/origin/main "$fake" && git clean -qfd bench/results

ev="$work/ev-goenv"
# Each Go variable that changes a build or a run, set in the shell: refused.
ok=0
for v in GOWORK GOEXPERIMENT CGO_ENABLED GODEBUG GOMAXPROCS GOGC GOMEMLIMIT; do
  s=$(env "$v=x" bash -c "$(declare -f run); ev='$ev' work='$work'; run goenv-$v batch-on-250")
  { [ "$s" = 1 ] && grep -q "$v is set; a measurement builds and runs without it" "$work/goenv-$v.txt" && [ "$(ran "goenv-$v")" = 0 ]; } || { ok=1; cat "$work/goenv-$v.txt"; }
done
[ "$ok" = 0 ] && [ ! -e "$ev/phase1-trials" ]
verdict "each Go variable that changes the build or the run is refused" $? goenv

ev="$work/ev-goflags"
# A build flag in GOFLAGS (from the environment, or from go env -w, in a go env file of
# its own), -buildvcs=false (no commit in the results), and a Go setting other than the
# default, are refused; so is a go that fails any of the four calls gocheck makes (a
# wrapper first on PATH that fails the call whose words match GOFAIL_ON).
printf 'GOFLAGS=-race\n' > "$work/go.env-race"
# shellcheck disable=SC2016 # $*, $GOFAIL_ON and $@ are the wrapper's own, not expanded here
mkdir -p "$work/gofail" && printf '#!/usr/bin/env bash\n# shellcheck disable=SC2254\ncase "$*" in $GOFAIL_ON) exit 1 ;; esac\nexec %s "$@"\n' "$(printf %q "$(command -v go)")" > "$work/gofail/go" &&
  chmod +x "$work/gofail/go"
failclosed() { # failclosed <name> <var> <wrapper folder> <pattern:message>...: each call refused
  local name=$1 var=$2 dir=$3 call n=0 s ok=0; shift 3
  for call in "$@"; do
    n=$((n + 1))
    s=$(env "$var=${call%%:*}" PATH="$dir:$PATH" bash -c "$(declare -f run); ev='$ev' work='$work'; run $name-$n batch-on-250")
    { [ "$s" = 1 ] && grep -qF "phase1.sh: ${call#*:}" "$work/$name-$n.txt" && [ "$(ran "$name-$n")" = 0 ]; } ||
      { ok=1; cat "$work/$name-$n.txt"; }
  done
  return $ok
}
s=$(GOFLAGS=-race run goflags batch-on-250) && s2=$(GOAMD64=v3 run goamd64 batch-on-250) &&
  s3=$(GOENV="$work/go.env-race" run goenvfile batch-on-250) && s4=$(GOFLAGS=-buildvcs=false run novcs batch-on-250) &&
  s5=$(GOFIPS140=latest run gofips batch-on-250)
[ "$s" = 1 ] && grep -q 'GOFLAGS has -race' "$work/goflags.txt" && [ "$(ran goflags)" = 0 ] &&
  [ "$s2" = 1 ] && grep -q "GOAMD64 is not Go's default" "$work/goamd64.txt" && [ "$(ran goamd64)" = 0 ] &&
  [ "$s3" = 1 ] && grep -q 'GOFLAGS has -race' "$work/goenvfile.txt" && [ "$(ran goenvfile)" = 0 ] &&
  [ "$s4" = 1 ] && grep -q 'GOFLAGS has -buildvcs=false' "$work/novcs.txt" && [ "$(ran novcs)" = 0 ] &&
  [ "$s5" = 1 ] && grep -q "GOFIPS140 is not Go's default" "$work/gofips.txt" && [ "$(ran gofips)" = 0 ] &&
  failclosed gofail GOFAIL_ON "$work/gofail" 'env GOFLAGS:go env GOFLAGS failed; stopping' \
    'env -changed:go env -changed failed; stopping' 'version:go version failed; stopping' \
    'env GOFLAGS GOTOOLCHAIN *:go env failed; stopping' && [ ! -e "$ev/phase1-trials" ]
verdict "a build flag in GOFLAGS, or a Go setting other than the default, is refused" $? goflags

ev="$work/ev-gochange"
# The Go set-up changed during the runs (go env -w, by the fake, in its first run): that
# run does not count (its status says why), and the next run is not made.
: > "$work/go.env-change"
s=$(GOENV="$work/go.env-change" FAKE_GOENV_W=batch-on-250 run gochange batch-on)
[ "$s" = 1 ] && grep -q 'the Go set-up changed during the runs' "$work/gochange.txt" && [ "$(ran gochange)" = 1 ] &&
  [ "$(cat "$ev"/phase1-trials/*/batch-on-250/run1.status)" = "exit 0; the Go set-up changed during the run" ]
verdict "a Go set-up that changes during the runs stops them" $? gochange

ev="$work/ev-gorefused"
# The Go set-up changed during a run to one that is refused (GOAMD64=v3): that run does
# not count (its status says why), and the next run is not made.
: > "$work/go.env-refused"
s=$(GOENV="$work/go.env-refused" FAKE_GOENV_W=batch-on-250 FAKE_GOENV_W_VALUE=GOAMD64=v3 run gorefused batch-on)
[ "$s" = 1 ] && grep -q "GOAMD64 is not Go's default" "$work/gorefused.txt" && [ "$(ran gorefused)" = 1 ] &&
  grep -q 'batch-on-250 run 1 does not count: the Go set-up after it was refused or could not be read' "$work/gorefused.txt" &&
  grep -qx 'exit 0; the Go set-up after the run was refused or could not be read; see [0-9-]*/phase1-[0-9TZ]*/batch-on-250-run1.out in the evidence folder' "$ev"/phase1-trials/*/batch-on-250/run1.status &&
  grep -q "GOAMD64 is not Go's default" "$ev"/*/phase1-*/batch-on-250-run1.out && ! grep -rqF "$work" "$ev/phase1-trials"
verdict "a Go set-up refused after a run stops the runs, and that run does not count" $? gorefused

ev="$work/ev-goprerun"
# The Go set-up changed during a run that left no result (so no check follows it): the
# check before the next run stops the call, and that run is not made.
: > "$work/go.env-prerun"
s=$(GOENV="$work/go.env-prerun" FAKE_GOENV_W=batch-on-250 FAKE_NO_RESULT=batch-on-250 run goprerun batch-on)
[ "$s" = 1 ] && grep -q 'the Go set-up changed during the runs' "$work/goprerun.txt" && [ "$(ran goprerun)" = 1 ]
verdict "a Go set-up changed during a run that left no result stops the runs before the next" $? goprerun

ev="$work/ev-gosetup"
# A later call at the same commit with another Go set-up (GOFLAGS differs here) is
# refused; so is one whose attempt has a start but no go-setup recorded.
s=$(run gosetup-1 batch-on-250) && s2=$(GOFLAGS=-buildvcs=true run gosetup-2 batch-on-250)
[ "$s" = 0 ] && [ "$s2" = 1 ] && grep -q 'the Go set-up is not the one this attempt started with' "$work/gosetup-2.txt" &&
  grep -q '^go version go' "$(echo "$ev"/phase1-trials/*)/go-setup" && rm "$(echo "$ev"/phase1-trials/*)/go-setup" &&
  s3=$(run gosetup-3 batch-on-250) && [ "$s3" = 1 ] && grep -q 'has no go-setup recorded' "$work/gosetup-3.txt" && [ "$(ran gosetup-3)" = 0 ]
verdict "a later call with another Go set-up, or with none recorded, is refused" $? gosetup

ev="$work/ev-untracked"
# An untracked Go file hidden from a plain git status (status.showUntrackedFiles=no) still
# makes the tree not clean: Go would build it in, and its own mark of a modified tree
# would not see it.
git config status.showUntrackedFiles no && touch cmd/assignd/stray.go
s=$(run untracked batch-on-250)
rm -f cmd/assignd/stray.go && git config --unset status.showUntrackedFiles
[ "$s" = 1 ] && grep -q 'the tree is not clean' "$work/untracked.txt" && [ "$(ran untracked)" = 0 ]
verdict "an untracked file is seen even when git status is set to hide it" $? untracked

ev="$work/ev-ignored"
# An ignored Go file, and a changed tracked file marked assume-unchanged: not clean.
echo stray_ignored.go >> .git/info/exclude && touch cmd/assignd/stray_ignored.go
s=$(run ignored batch-on-250)
rm -f cmd/assignd/stray_ignored.go && sed -i '/^stray_ignored.go$/d' .git/info/exclude
echo "changed" >> README.md && git update-index --assume-unchanged README.md
s2=$(run unchanged batch-on-250)
git update-index --no-assume-unchanged README.md && git checkout -q -- README.md
echo "changed" >> README.md && git update-index --skip-worktree README.md
s3=$(run skipped batch-on-250)
git update-index --no-skip-worktree README.md && git checkout -q -- README.md
# An ignored Go file listed before many other ignored files (over the 64 KiB a pipe
# holds): a listing cut short must not pass for clean.
printf 'a_ignored.go\nzz_ignored/\n' >> .git/info/exclude && touch a_ignored.go && mkdir zz_ignored &&
  (cd zz_ignored && seq -f 'file-with-a-long-name-%05g' 6000 | xargs touch)
s4=$(run biglist batch-on-250)
rm -rf a_ignored.go zz_ignored && sed -i '/^a_ignored.go$/d; /^zz_ignored\/$/d' .git/info/exclude
# An ignored .syso object in a package's folder (a Go build links it in): not clean.
echo stray_ignored.syso >> .git/info/exclude && touch cmd/assignd/stray_ignored.syso
s5=$(run ignoredsyso batch-on-250)
rm -f cmd/assignd/stray_ignored.syso && sed -i '/^stray_ignored.syso$/d' .git/info/exclude
# Each of the other files a Go build takes from a package's folder (cgo, assembly, Fortran
# and SWIG sources and headers), ignored: not clean, and named. This list is kept apart
# from the runner's, so that a name missing or mistyped there fails here.
ignfails=""
for e in c cc cxx cpp m h hh hpp hxx s S sx f F for f90 swig swigcxx; do
  echo "stray_ignored.$e" >> .git/info/exclude && touch "cmd/assignd/stray_ignored.$e"
  se=$(run "ignored-$e" batch-on-250)
  rm -f "cmd/assignd/stray_ignored.$e" && sed -i "/^stray_ignored\.$e\$/d" .git/info/exclude
  { [ "$se" = 1 ] && grep -qF "the tree is not clean (ignored Go files: cmd/assignd/stray_ignored.$e)" "$work/ignored-$e.txt" &&
    [ "$(ran "ignored-$e")" = 0 ]; } || ignfails="$ignfails .$e"
done
# Each part that failed is named in the message, so that a failure shows its own reason.
{ [ "$s" = 1 ] && grep -q 'the tree is not clean (ignored Go files: cmd/assignd/stray_ignored.go)' "$work/ignored.txt" && [ "$(ran ignored)" = 0 ]; } ||
  ignfails=" .go$ignfails"
{ [ "$s5" = 1 ] && grep -q 'the tree is not clean (ignored Go files: cmd/assignd/stray_ignored.syso)' "$work/ignoredsyso.txt" && [ "$(ran ignoredsyso)" = 0 ]; } ||
  ignfails="$ignfails .syso"
{ [ "$s2" = 1 ] && grep -q 'the tree is not clean (files marked assume-unchanged or skip-worktree: README.md)' "$work/unchanged.txt" && [ "$(ran unchanged)" = 0 ]; } ||
  ignfails="$ignfails assume-unchanged"
{ [ "$s3" = 1 ] && grep -q 'the tree is not clean (files marked assume-unchanged or skip-worktree: README.md)' "$work/skipped.txt" && [ "$(ran skipped)" = 0 ]; } ||
  ignfails="$ignfails skip-worktree"
{ [ "$s4" = 1 ] && grep -q 'the tree is not clean (ignored Go files: a_ignored.go)' "$work/biglist.txt" && [ "$(ran biglist)" = 0 ]; } ||
  ignfails="$ignfails long-listing"
[ -z "$ignfails" ] || { echo "not refused as not clean, or not named:$ignfails" >> "$work/ignored.txt"; false; }
verdict "an ignored Go file, .syso object or other Go build file, or a tracked file marked assume-unchanged or skip-worktree, is not clean" $? ignored

ev="$work/ev-gitfail"
# A git that fails any of clean's three listings (a wrapper first on PATH that fails the
# call whose words match GITFAIL_ON): not clean.
# shellcheck disable=SC2016 # $*, $GITFAIL_ON and $@ are the wrapper's own, not expanded here
mkdir -p "$work/gitfail" && printf '#!/usr/bin/env bash\n# shellcheck disable=SC2254\ncase "$*" in $GITFAIL_ON) exit 1 ;; esac\nexec %s "$@"\n' "$(printf %q "$(command -v git)")" > "$work/gitfail/git" &&
  chmod +x "$work/gitfail/git"
failclosed gitfail GITFAIL_ON "$work/gitfail" 'status *:the tree is not clean (git status failed)' \
  'ls-files --others *:the tree is not clean (git ls-files failed)' 'ls-files -v:the tree is not clean (git ls-files -v failed)' &&
  [ ! -e "$ev/phase1-trials" ]
verdict "a git that fails a listing means the tree is not clean" $? gitfail-1

ev="$work/ev-signal"
# A signal to the runner during a run (the fake sleeps 60 s) stops that run at once, and
# no later run starts; the run stays recorded as cut off.
rm -f "$work/fake.pid"
PHASE1_EVIDENCE=$ev FAKE_SLEEP=batch-on-500 FAKE_PIDFILE="$work/fake.pid" bash bench/phase1.sh batch-on > "$work/signal.txt" 2>&1 &
runner=$!
for _ in $(seq 200); do [ -s "$work/fake.pid" ] && break; sleep 0.1; done
t0=$SECONDS
kill -TERM "$runner"; wait "$runner"; s=$?
[ "$s" = 130 ] && [ $((SECONDS - t0)) -lt 30 ] && [ -s "$work/fake.pid" ] && ! kill -0 "$(cat "$work/fake.pid")" 2> /dev/null &&
  grep -q 'stopped by a signal; the run in progress does not count' "$work/signal.txt" && [ "$(ran signal)" = 2 ] &&
  [ "$(cat "$ev"/phase1-trials/*/batch-on-500/run1.status)" = "started; did not finish" ] && [ ! -e "$(echo "$ev"/phase1-trials/*)/batch-on-1000" ]
verdict "a signal to the runner stops the run in progress and every later one" $? signal

ev="$work/ev-machine"
# Every run counts on its own, but one says it ran on another machine: the summary finds a
# problem, and the whole call says so and fails.
s=$(FAKE_MACHINE=batch-off-2000 run machine)
[ "$s" = 1 ] && [ "$(ran machine)" = 24 ] && ! grep -q '^phase1.sh: did not count' "$work/machine.txt" &&
  grep -q 'every run counts, but the summary finds a problem' "$work/machine.txt"
verdict "runs that count on their own, but not together, fail a whole call" $? machine
git checkout -q -- . && git clean -qfd bench/results

ev="../ev-relative"
# A relative evidence folder is taken from the repository's root, not from the folder the
# script is called from: called from cmd/, ../ev-relative is beside the clone, not in it.
s=$(cd cmd && PHASE1_EVIDENCE=$ev timeout 300 bash ../bench/phase1.sh batch-on-250 > "$work/relative.txt" 2>&1; echo $?)
[ "$s" = 0 ] && [ "$(ran relative)" = 3 ] && [ -d "$work/ev-relative/phase1-trials" ] && [ ! -e "$work/repo/ev-relative" ]
verdict "a relative evidence folder is taken from the repository's root" $? relative

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
