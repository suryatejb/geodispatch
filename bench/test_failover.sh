#!/usr/bin/env bash
# Tests of bench/failover.sh, in a throwaway clone of the current commit, with a fake go
# first on PATH, whose "go test -c" gives a fake test binary that writes a run's files at
# once, as the failure test would, and a cmd.exe that answers nothing, so that no case, even
# with a fault planted in the script, can find the real evidence folder (it stops at "not in
# WSL"). No replica, no network.
#
#   bash bench/test_failover.sh
#
# Needs git and python3. Exits 1 if any case fails.
set -uo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
# failover.sh's own temporary folder goes in here too: a case that kills it with SIGKILL
# leaves that folder, which this trap then removes.
mkdir -p "$work/t"
git clone -q "$repo" "$work/repo" || exit 1
cd "$work/repo" || exit 1
git checkout -q "$(git -C "$repo" rev-parse HEAD)" && git switch -q -c test || exit 1
commit() { git -c user.email=test@example.invalid -c user.name=test commit -q "$@"; }
# The fake commit stands for main: failover.sh measures only a HEAD that origin/main contains.
git update-ref refs/remotes/origin/main HEAD
fake="$(git rev-parse HEAD)"

cat > "$work/fake.test" <<'FAKE'
#!/usr/bin/env bash
# Fake failure-test binary. It refuses to run unless it is asked for the good case at
# production's tick, as failover.sh must ask. FAKE_* pick, by run number, a run that
# fails, one at the test tick, one whose checks found a problem, one that leaves a stray
# file in the tree, one that commits in it; FAKE_KILL_RUNNER kills failover.sh itself.
out="$GEODISPATCH_FAILURE_OUT"
n="${out##*/run}"
if [ "${GEODISPATCH_FAILURE_TICK:-}" != production ]; then echo "fake: GEODISPATCH_FAILURE_TICK is '${GEODISPATCH_FAILURE_TICK:-}'" >&2; exit 9; fi
case " $* " in *" -test.run ^TestFailureLeaderKilledUnderLoad\$/^leader_killed\$ "*) ;; *) echo "fake: asked for $*" >&2; exit 9 ;; esac
root="$(git rev-parse --show-toplevel)"
[ "${FAKE_KILL_RUNNER:-}" = "$n" ] && { kill -9 "$(ps -o ppid= -p "$PPID" | tr -d ' ')" 2> /dev/null; kill -9 "$PPID"; exit 1; }
[ "${FAKE_FAIL:-}" = "$n" ] && { echo "--- FAIL: fake"; exit 1; }
[ "${FAKE_DIRTY:-}" = "$n" ] && touch "$root/stray"
[ "${FAKE_COMMIT_DURING:-}" = "$n" ] && git -C "$root" -c user.email=test@example.invalid -c user.name=test commit -q --allow-empty -m during
tick=100ms; [ "${FAKE_TEST_TICK:-}" = "$n" ] && tick=250ms
problems='[]'; [ "${FAKE_PROBLEM:-}" = "$n" ] && problems='["planted"]'
first=$((700 + 10 * n)); [ "${FAKE_SLOW:-}" = "$n" ] && first=2000
cat > "$out/leader-killed.json" <<JSON
{"Name": "leader killed", "Tick": "$tick", "ElectionTicks": 10, "Report": {"Problems": $problems},
 "SnapshotEvery": 20, "KeepEntries": 100, "TryTimeoutMs": 300, "DataFS": "ext4",
 "ElectionMs": 600, "FirstAnsweredMs": $first, "UnavailableMs": $((first + 300)), "LongestGapMs": $((first + 100)),
 "CatchUp": {"RestartedMs": -3000, "SentMs": -1950, "AnsweredMs": -1800, "Installs": [{"AtMs": -2500, "Index": 321}]}}
JSON
printf 'client,kind,key,start_ms,end_ms,outcome,code\n0,assign,k1,-50.000,10.000,2,\n0,assign,k2,300.000,%s.000,1,OK\n' "$first" > "$out/leader-killed.csv"
echo "--- PASS: fake"
FAKE
chmod +x "$work/fake.test"
mkdir -p "$work/gobin"
cat > "$work/gobin/go" <<'GO'
#!/usr/bin/env bash
# Fake go: "go test -c -o <bin>" gives the fake test binary (FAKE_GO_DIRTY: and leaves a
# stray file in the tree while it builds); FAKE_GOFLAGS is what "go env GOFLAGS" says.
case "$1 $2" in
  "test -c") cp "$FAKE_BIN" "$4"; [ -n "${FAKE_GO_DIRTY:-}" ] && touch "$(git rev-parse --show-toplevel)/stray"; exit 0 ;;
  "version "*) echo "go version go0.0 fake/amd64" ;;
  "env GOFLAGS") echo "${FAKE_GOFLAGS:-}" ;;
esac
GO
printf '#!/usr/bin/env bash\n# Fake cmd.exe: answers nothing, as outside WSL.\nexit 0\n' > "$work/gobin/cmd.exe"
chmod +x "$work/gobin/go" "$work/gobin/cmd.exe"
export PATH="$work/gobin:$PATH" FAKE_BIN="$work/fake.test"

fails=0
run() { # run <name>: the script, output in $work/<name>.txt; prints its exit status
  TMPDIR="$work/t" FAILOVER_EVIDENCE=$ev FAILOVER_CPUS=0 timeout 120 bash bench/failover.sh > "$work/$1.txt" 2>&1
  echo $?
}
verdict() {
  if [ "$2" = 0 ]; then echo "ok: $1"; else echo "FAILED: $1"; fails=$((fails + 1)); cat "$work/$3.txt"; fi
}
ran() { grep -c '^failover.sh: run [0-9]* (' "$work/$1.txt"; }
rec() { echo "$ev/phase1-failover-results/$(git rev-parse HEAD | cut -c1-12)"; }
reset() { git reset -q --hard "$fake" && git update-ref refs/remotes/origin/main "$fake" && git clean -qfd; }

ev="$work/ev-whole"
# Ten runs, each at production's tick, copied into the repo with a summary that judges the target.
s=$(run whole)
[ "$s" = 0 ] && [ "$(ran whole)" = 10 ] && [ "$(find bench/results/phase1-failover -name run.status | wc -l)" = 10 ] &&
  [ "$(cat bench/results/phase1-failover/run*/run.status | sort -u)" = "exit 0" ] &&
  [ "$(cat bench/results/phase1-failover/run*/commit | sort -u)" = "$fake" ] &&
  [ "$(find bench/results/phase1-failover -name machine | wc -l)" = 10 ] && ! grep -rqF "$work" bench/results/phase1-failover &&
  [ "$(cat bench/results/phase1-failover/run*/binary | sort -u)" = "built by failover.sh from $fake" ] &&
  [ "$(sed 's/.*, from //' bench/results/phase1-failover/run*/memory | sort -u)" = /proc/meminfo ] &&
  [ "$(find bench/results/phase1-failover -name clocks | wc -l)" = 10 ] &&
  grep -q "^| ${fake:0:12} (reported here) | [0-9T:Z-]* | 10 of 10 | met |$" bench/results/phase1-failover/attempts.md &&
  python3 -c 'import json, sys; s = json.load(open(sys.argv[1])); sys.exit(0 if s["target_met"] is True and s["counted"] == 10 and s["drawn"] == 5 and not s.get("problems") else 1)' bench/results/phase1-failover/summary.json
verdict "ten runs at production's tick are recorded, copied into the repo without a local path, and judged" $? whole
git checkout -q -- . && git clean -qfd bench/results
s=$(run again)
[ "$s" = 0 ] && [ "$(ran again)" = 0 ] && [ "$(grep -c 'recorded before (exit 0); not run again' "$work/again.txt")" = 10 ]
verdict "a run recorded before is kept, not run again" $? again
reset

ev="$work/ev-slow"
# One run writable again only at 2 s: the target is not met.
s=$(FAKE_SLOW=4 run slow)
[ "$s" = 0 ] && python3 -c 'import json, sys; s = json.load(open(sys.argv[1])); sys.exit(0 if s["target_met"] is False else 1)' bench/results/phase1-failover/summary.json &&
  grep -q 'not met' bench/results/phase1-failover/summary.md
verdict "one run writable again only at 2 s fails the target" $? slow
reset

ev="$work/ev-fail"
# A run whose test failed does not count, and the target is not judged.
s=$(FAKE_FAIL=3 run fail)
[ "$s" = 1 ] && grep -q 'did not count: run 3' "$work/fail.txt" && grep -q '^exit 1; see [0-9-]*/failover-[0-9TZ]*/run3.out in the evidence folder$' "$(rec)/run3/run.status" &&
  python3 -c 'import json, sys; s = json.load(open(sys.argv[1])); sys.exit(0 if s["target_met"] is None and s["counted"] == 9 else 1)' bench/results/phase1-failover/summary.json
verdict "a run whose test failed does not count, without a local path, and the target is not judged" $? fail
reset

ev="$work/ev-tick"
# A run at the test tick does not count.
s=$(FAKE_TEST_TICK=2 run tick)
[ "$s" = 1 ] && grep -q "not at production's timing: tick '250ms'" "$work/tick.txt"
verdict "a run at the test tick does not count" $? tick
reset

ev="$work/ev-problem"
# A run whose checks found a problem does not count.
s=$(FAKE_PROBLEM=7 run problem)
[ "$s" = 1 ] && grep -q "the failure test's checks found problems" "$work/problem.txt" && grep -q 'did not count: run 7' "$work/problem.txt"
verdict "a run whose checks found a problem does not count" $? problem
reset

ev="$work/ev-cut"
# A run cut off before its end (run.status still says it started) is not run again, and does not count.
mkdir -p "$(rec)/run1" && echo "started; did not finish" > "$(rec)/run1/run.status"
s=$(run cut)
[ "$s" = 1 ] && [ "$(ran cut)" = 9 ] && grep -q 'run 1: recorded before (started; did not finish); not run again' "$work/cut.txt" &&
  grep -q 'did not count: run 1' "$work/cut.txt"
verdict "a run that was cut off is not run again, and does not count" $? cut
reset

ev="$work/ev-killed"
# The runner killed during a run: that run stays recorded as cut off, and is not run again.
s=$(FAKE_KILL_RUNNER=2 run killed)
[ "$s" = 137 ] && [ "$(cat "$(rec)/run2/run.status")" = "started; did not finish" ] && s=$(run killed-again) && [ "$s" = 1 ] &&
  [ "$(ran killed-again)" = 8 ] && grep -q 'run 2: recorded before (started; did not finish); not run again' "$work/killed-again.txt" &&
  grep -q 'left by an earlier call that was killed (remove it): .*/failover-work\.' "$work/killed-again.txt"
verdict "a run whose runner was killed is not run again, does not count, and its work folder is listed" $? killed-again
rm -rf "$work/t" && mkdir -p "$work/t"
reset

ev="$work/ev-memory"
printf 'MemTotal: 16000000 kB\nMemAvailable: 2000000 kB\n' > "$work/meminfo"
s=$(FAILOVER_MEMINFO="$work/meminfo" run memory)
[ "$s" = 1 ] && grep -q 'under 3 GB; stopping' "$work/memory.txt" && [ "$(ran memory)" = 0 ] && [ ! -e "$ev/phase1-failover-results" ]
verdict "too little memory stops the script before a run, and leaves no attempt" $? memory

ev="$work/ev-memory-test"
# A memory figure from the tests' hook: the runs are made, and none counts.
printf 'MemTotal: 16000000 kB\nMemAvailable: 8000000 kB\n' > "$work/meminfo-big"
s=$(FAILOVER_MEMINFO="$work/meminfo-big" run memory-test)
[ "$s" = 1 ] && [ "$(ran memory-test)" = 10 ] && [ "$(grep -c 'the memory figure is not from /proc/meminfo' "$work/memory-test.txt")" -ge 10 ]
verdict "runs whose memory figure came from the tests' hook do not count" $? memory-test
reset

ev="$work/ev-goflags"
# A build flag in GOFLAGS (the race detector, say) is refused; -buildvcs is not a build flag of that kind.
s=$(FAKE_GOFLAGS="-buildvcs=false -race" run goflags)
[ "$s" = 1 ] && grep -q 'GOFLAGS has -race' "$work/goflags.txt" && [ "$(ran goflags)" = 0 ] &&
  s=$(FAKE_GOFLAGS="-buildvcs=false" run goflags-vcs) && [ "$s" = 0 ] && [ "$(ran goflags-vcs)" = 10 ]
verdict "a build flag in GOFLAGS is refused" $? goflags
reset

ev="$work/ev-dirty"
touch stray
s=$(run dirty)
[ "$s" = 1 ] && grep -q 'the tree is not clean' "$work/dirty.txt"
verdict "a tree that isn't clean is refused" $? dirty
rm -f stray

ev="$work/ev-changed"
# A tree that changes during a run: that run gets no commit, so it does not count, and the next one is not made.
s=$(FAKE_DIRTY=1 run changed)
[ "$s" = 1 ] && grep -q 'the tree changed during the runs: it is not clean' "$work/changed.txt" && [ "$(ran changed)" = 1 ] &&
  [ ! -e "$(rec)/run1/commit" ] && ! python3 bench/summarize_failover.py --check "$(rec)/run1" > /dev/null
verdict "a tree that changes during a run: that run is not credited to the commit, and the runs stop" $? changed
reset

ev="$work/ev-moved"
s=$(FAKE_COMMIT_DURING=1 run moved)
[ "$s" = 1 ] && grep -q 'HEAD moved during the runs' "$work/moved.txt" && [ "$(ran moved)" = 1 ]
verdict "a HEAD that moves during the runs stops them" $? moved
reset

ev="$work/ev-branch"
commit --allow-empty -m "not on main"
s=$(run branch)
[ "$s" = 1 ] && grep -q 'HEAD is not on origin/main' "$work/branch.txt" && [ "$(ran branch)" = 0 ]
verdict "a commit that is not on main is refused" $? branch
reset

ev="$work/ev-hooks"
# The memory hook left set in a shell, without FAILOVER_EVIDENCE: refused before anything
# runs. (Past that check the script would look for the real evidence folder, which the fake
# cmd.exe keeps it from finding: see the next case.)
TMPDIR="$work/t" FAILOVER_MEMINFO="$work/meminfo" timeout 120 bash bench/failover.sh > "$work/hooks.txt" 2>&1; s=$?
[ "$s" = 1 ] && grep -q 'FAILOVER_MEMINFO is for the script.s tests, with FAILOVER_EVIDENCE' "$work/hooks.txt" && [ "$(ran hooks)" = 0 ]
verdict "a test hook set without FAILOVER_EVIDENCE is refused" $? hooks

# Without FAILOVER_EVIDENCE, outside WSL (cmd.exe answers nothing): it stops before it
# writes anything.
TMPDIR="$work/t" timeout 120 bash bench/failover.sh > "$work/nowsl.txt" 2>&1; s=$?
[ "$s" = 1 ] && grep -q 'not in WSL; set FAILOVER_EVIDENCE' "$work/nowsl.txt" && [ "$(ran nowsl)" = 0 ]
verdict "without FAILOVER_EVIDENCE outside WSL, nothing is written" $? nowsl

ev="$work/ev-attempts"
# An attempt at another commit: attempts.md lists both, the earlier one with its verdict.
s=$(FAKE_SLOW=3 run attempts-1)
git checkout -q -- . && git clean -qfd bench/results
commit --allow-empty -m "a second attempt" && git update-ref refs/remotes/origin/main HEAD
sleep 1 # so that the second attempt starts a second later
s2=$(run attempts-2)
a=bench/results/phase1-failover/attempts.md
[ "$s" = 0 ] && [ "$s2" = 0 ] && [ "$(grep -c '^| [0-9a-f]\{12\}' "$a")" = 2 ] &&
  grep -q "^| ${fake:0:12} | [0-9T:Z-]* | 10 of 10 | not met |$" "$a" &&
  grep -q "^| $(git rev-parse HEAD | cut -c1-12) (reported here) | [0-9T:Z-]* | 10 of 10 | met |$" "$a" &&
  [ "$(grep -n "^| ${fake:0:12} " "$a" | cut -d: -f1)" -lt "$(grep -n "(reported here)" "$a" | cut -d: -f1)" ]
verdict "every attempt, at every commit, is listed in the order they started, with its verdict" $? attempts-2
git checkout -q -- . && git clean -qfd bench/results
reset

ev="$work/ev-build"
# The binary is built by the script itself (the fake go): each run says so; and a tree
# that changes while it builds is refused.
s=$(FAKE_GO_DIRTY=1 run build-dirty)
rm -f stray
[ "$s" = 1 ] && grep -q 'the tree or HEAD changed while the test binary was built' "$work/build-dirty.txt" && [ "$(ran build-dirty)" = 0 ] &&
  s=$(run build) && [ "$s" = 0 ] && [ "$(ran build)" = 10 ] &&
  [ "$(cat bench/results/phase1-failover/run*/binary | sort -u)" = "built by failover.sh from $fake" ]
verdict "the script's own binary is recorded as built by it, and a tree that changes while it builds is refused" $? build
git checkout -q -- . && git clean -qfd bench/results
reset

ev="$work/ev-lock"
# The Phase 1 measurements' lock held: refused, so the two never run together.
mkdir -p "$ev"
exec 8> "$ev/phase1.lock"
flock -n 8
s=$(run lock)
exec 8>&-
[ "$s" = 1 ] && grep -q 'another measurement is running' "$work/lock.txt" && [ "$(ran lock)" = 0 ] && [ ! -e "$ev/phase1-failover-results" ]
verdict "a call beside a running measurement is refused, and leaves no attempt" $? lock

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
