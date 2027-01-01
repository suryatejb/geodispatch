#!/usr/bin/env bash
# Tests of tools/e2e_assign.sh with a fake tools/assigntest.sh (E2E_ASSIGNTEST), so that
# each of its own checks has a run it must fail: the run script's exit status, a run that
# left no result or more than one, a result with a valid verdict that does not pass
# tools/e2e_check.py, a run past its limit and a run stopped by a signal (each of which must
# leave nothing running, and let the run script's own EXIT trap clean up), and a keep
# directory that is not empty; and a fake run script is said to be one.
# The real run is CI's e2e job. Needs git and python3. Exits 1 if any case fails.
set -uo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root" || exit 1
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
# The fake: FAKE says what it does. It writes, as the real script would, a result built
# from this checkout's HEAD into GEODISPATCH_EVIDENCE, with every field the checks read.
cat > "$work/fake.sh" <<'FAKE'
#!/usr/bin/env bash
set -eu
write() {
  python3 - "$1" "$(git rev-parse HEAD)" "$2" <<'PY'
import json, sys
sys.path.insert(0, "tools")
import test_e2e_check as t
d = t.good()
d["git_commit"] = d["server"]["info"]["git_commit"] = sys.argv[2]
if sys.argv[3] == "invalid":
    d["valid"], d["invalid_because"] = False, ["planted"]
if sys.argv[3] == "unchecked":  # a valid verdict, but the election check's record missing
    del d["server"]["raft_checks"]
with open(sys.argv[1], "w", encoding="utf-8") as f:
    json.dump(d, f)
PY
}
case "$FAKE" in
  good) write "$GEODISPATCH_EVIDENCE/a.json" good ;;
  invalid) write "$GEODISPATCH_EVIDENCE/a.json" invalid; exit 3 ;;
  replica) write "$GEODISPATCH_EVIDENCE/a.json" good; exit 1 ;;
  none) exit 1 ;;
  two) write "$GEODISPATCH_EVIDENCE/a.json" good; write "$GEODISPATCH_EVIDENCE/b.json" good ;;
  unchecked) write "$GEODISPATCH_EVIDENCE/a.json" unchecked ;;
  # As tools/assigntest.sh: a folder its EXIT trap removes, and a process under a timeout,
  # in a process group of its own. The process writes its own PID, which the test checks.
  hang)
    mkdir "$HANG_DIR"
    trap 'rm -rf "$HANG_DIR"' EXIT
    timeout 300 bash -c 'echo $$ > "$0"; exec sleep 299' "$HANG_PID" &
    wait ;;
esac
FAKE

fails=0
case_() { # case_ <name> <FAKE> <want exit> <want text>
  local s=0
  FAKE="$2" E2E_ASSIGNTEST="$work/fake.sh" timeout -s TERM "${OUTER:-60}" bash tools/e2e_assign.sh > "$work/$1.txt" 2>&1 || s=$?
  if [ "$s" = "$3" ] && grep -q -- "$4" "$work/$1.txt"; then
    echo "ok: $1"
  else
    echo "FAILED: $1 (exit $s, want $3 and '$4')"
    cat "$work/$1.txt"
    fails=$((fails + 1))
  fi
}
case_ "a run that counts passes" good 0 "the run counts, and every check ran"
case_ "an invalid run fails, saying why" invalid 1 "assignload says the run is invalid"
case_ "a valid result from a run script that failed fails" replica 1 "exited with status 1"
case_ "a run that left no result fails" none 1 "left no result"
case_ "a run that left two results fails" two 1 "expected one result, found 2"
case_ "a valid verdict with a check not recorded fails" unchecked 1 "the election check's state"
case_ "a fake run script is said to be one" good 0 "FAKE RUN SCRIPT"
# gone_ <what> <pid file> <folder>: only the process the fake recorded is checked, never a
# process found by name; a process killed but not yet reaped is given up to 2 s.
gone_() {
  local n=0
  if [ ! -s "$2" ]; then
    echo "FAILED: $1: the hanging fake did not record its process"; fails=$((fails + 1)); return
  fi
  while kill -0 "$(cat "$2")" 2> /dev/null && [ "$n" -lt 10 ]; do sleep 0.2; n=$((n + 1)); done
  if kill -0 "$(cat "$2")" 2> /dev/null; then
    echo "FAILED: $1 left its process $(cat "$2") running"
    kill "$(cat "$2")"; fails=$((fails + 1))
  elif [ -e "$3" ]; then
    echo "FAILED: $1 stopped its run script before the script's EXIT trap could clean up"; fails=$((fails + 1))
  else
    echo "ok: $1 left nothing running, and the run script cleaned up"
  fi
}
HANG_PID="$work/hang.pid" HANG_DIR="$work/hang" E2E_TIMEOUT=3 case_ "a run past its limit fails" hang 1 "timed out after 3 s"
gone_ "the timed-out run" "$work/hang.pid" "$work/hang"
# timeout sends SIGTERM to this script after 3 s, with the run's own limit far off.
HANG_PID="$work/hang2.pid" HANG_DIR="$work/hang2" E2E_TIMEOUT=300 OUTER=3 case_ "a run stopped by a signal fails" hang 124 "FAKE RUN SCRIPT"
gone_ "the run stopped by a signal" "$work/hang2.pid" "$work/hang2"
mkdir -p "$work/keep" && touch "$work/keep/old"
E2E_KEEP="$work/keep" case_ "a keep directory that is not empty is refused" good 2 "is not empty"

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
