#!/usr/bin/env bash
# Tests of tools/e2e_assign.sh with a fake tools/assigntest.sh (E2E_ASSIGNTEST), so that
# each of its own checks has a run it must fail: the run script's exit status, a run that
# left no result or more than one, a result with a valid verdict that does not pass
# tools/e2e_check.py, a run past its limit and a run stopped by SIGTERM or SIGQUIT (each of
# which must leave nothing running, and let the run script's own EXIT trap clean up), a
# signal to the script's process group (which must not stop its watchdog), a signal before
# the run's leader has written its session down, and a keep directory that is not empty,
# or a limit that is not a whole number; a second signal during the cleanup must not cut
# it short; a run that left processes behind is reported; a watchdog that outlived its
# script (killed by SIGKILL, so its trap never ran) must stop nothing; a fake run script
# is said to be one; and a run that passes prints no "Terminated" or "Killed" notice and
# leaves none of the script's own processes.
# The real run is CI's e2e job. Needs git and python3. Exits 1 if any case fails.
set -uo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root" || exit 1
work="$(mktemp -d)"
# The fakes' processes are stopped on any exit too, by the PIDs they recorded: the case that
# kills e2e_assign.sh with SIGKILL leaves its fake to this script.
stop_fakes() {
  local f
  for f in "$work"/*.pid; do
    if [ -s "$f" ]; then kill "$(cat "$f")" 2> /dev/null; fi
  done
}
trap 'stop_fakes; rm -rf "$work"' EXIT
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
  # slowhang: the same, with an EXIT trap that takes a second, so that a second signal
  # reaches e2e_assign.sh while it waits for the session to empty.
  hang | slowhang)
    mkdir "$HANG_DIR"
    if [ "$FAKE" = slowhang ]; then trap 'sleep 1; rm -rf "$HANG_DIR"' EXIT; else trap 'rm -rf "$HANG_DIR"' EXIT; fi
    timeout 300 bash -c 'echo $$ > "$0"; exec sleep 299' "$HANG_PID" &
    wait ;;
  # A valid run that leaves a process of its session running when it ends.
  leftover)
    write "$GEODISPATCH_EVIDENCE/a.json" good
    timeout 300 bash -c 'echo $$ > "$0"; exec sleep 298' "$HANG_PID" &
    n=0 # its PID written before the fake ends, so that the test has it to check
    while [ ! -s "$HANG_PID" ] && [ "$n" -lt 100 ]; do sleep 0.05; n=$((n + 1)); done
    ;;
esac
FAKE

fails=0
case_() { # case_ <name> <FAKE> <want exit> <want text>
  local s=0
  # --preserve-status: the exit status is e2e_assign.sh's own, also when timeout stops it;
  # -k: a script that hangs in its cleanup is killed 30 s later, not left to CI's limit.
  FAKE="$2" E2E_ASSIGNTEST="$work/fake.sh" timeout --preserve-status -k 30 -s "${SIG:-TERM}" "${OUTER:-60}" bash tools/e2e_assign.sh > "$work/$1.txt" 2>&1 || s=$?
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
# A stopped watchdog must not leave a "Terminated" or "Killed" notice, which would pass for
# a failure: the cleanup wakes it, and it ends by itself.
if grep -Eq "Terminated|Killed" "$work/a run that counts passes.txt"; then
  echo "FAILED: a run that counts prints no 'Terminated' or 'Killed' notice"
  cat "$work/a run that counts passes.txt"
  fails=$((fails + 1))
else
  echo "ok: a run that counts prints no 'Terminated' or 'Killed' notice"
fi
# The script's own process (its watchdog, which ignores SIGTERM) ends with it: none of its
# process group may be left once it has exited.
FAKE=good E2E_ASSIGNTEST="$work/fake.sh" timeout 60 bash tools/e2e_assign.sh > "$work/own.txt" 2>&1 &
own=$! # timeout leads a process group of its own
s=0
wait "$own" || s=$?
n=0 # a process killed but not yet reaped is given up to 2 s
while pgrep -g "$own" > /dev/null && [ "$n" -lt 10 ]; do sleep 0.2; n=$((n + 1)); done
if [ "$s" = 0 ] && ! pgrep -g "$own" > /dev/null; then
  echo "ok: a run that counts leaves none of its script's own processes"
else
  echo "FAILED: a run that counts left processes of its script's group (exit $s)"
  pgrep -a -g "$own"; cat "$work/own.txt"; fails=$((fails + 1))
  pkill -KILL -g "$own"
fi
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
    return
  fi
  rm -f "$2" # gone: its number may be reused, and stop_fakes must not kill it later
  if [ -e "$3" ]; then
    echo "FAILED: $1 stopped its run script before the script's EXIT trap could clean up"; fails=$((fails + 1))
  else
    echo "ok: $1 left nothing running, and the run script cleaned up"
  fi
}
HANG_PID="$work/hang.pid" HANG_DIR="$work/hang" E2E_TIMEOUT=3 case_ "a run past its limit fails" hang 1 "timed out after 3 s"
gone_ "the timed-out run" "$work/hang.pid" "$work/hang"
# timeout sends SIGTERM to this script after 3 s, with the run's own limit far off; it
# must exit as SIGTERM's usual status says (143).
HANG_PID="$work/hang2.pid" HANG_DIR="$work/hang2" E2E_TIMEOUT=300 OUTER=3 case_ "a run stopped by a signal fails" hang 143 "FAKE RUN SCRIPT"
gone_ "the run stopped by a signal" "$work/hang2.pid" "$work/hang2"
HANG_PID="$work/hang8.pid" HANG_DIR="$work/hang8" E2E_TIMEOUT=300 OUTER=3 SIG=QUIT case_ "a run stopped by SIGQUIT fails" hang 131 "FAKE RUN SCRIPT"
gone_ "the run stopped by SIGQUIT" "$work/hang8.pid" "$work/hang8"
# A signal to the script's process group (GNU timeout sends one) reaches the watchdog too,
# which must ignore it: had it ended at the moment the same signal's trap took the script out
# of its wait, bash could lose its exit status, and the cleanup would wait for the run. Here
# every process of the group but timeout and the script (the watchdog among them, which the
# case requires) gets HUP, INT, QUIT and TERM; the watchdog must still stop the run at its
# limit.
mkdir -p "$work/tmp9"
HANG_PID="$work/hang9.pid" HANG_DIR="$work/hang9" FAKE=hang E2E_ASSIGNTEST="$work/fake.sh" E2E_TIMEOUT=3 TMPDIR="$work/tmp9" \
  timeout -k 5 20 bash tools/e2e_assign.sh > "$work/group.txt" 2>&1 &
grp=$! # timeout leads a process group of its own
# Sampled once the watchdog is armed, so that the script's own wait for it is over, or at
# about 1 s for a script with no such file (main's, before this check), well before the 3 s
# limit.
n=0
while [ -z "$(find "$work/tmp9" -name armed 2> /dev/null)" ] && [ "$n" -lt 10 ]; do sleep 0.1; n=$((n + 1)); done
sleep 0.2
script="$(pgrep -P "$grp" -x bash)"
# The watchdog: the script's child in its process group (the run has a session of its own).
watchdog="$(pgrep -P "$script" -g "$grp")"
targets=() # the case tests nothing unless the watchdog is among them
for p in $(pgrep -g "$grp"); do
  if [ "$p" != "$grp" ] && [ "$p" != "$script" ]; then targets+=("$p"); fi
done
for sig in HUP INT QUIT TERM; do
  for p in "${targets[@]}"; do kill -s "$sig" "$p" 2> /dev/null; done
done
s=0
wait "$grp" || s=$?
if [ -z "$watchdog" ] || [[ " ${targets[*]} " != *" $watchdog "* ]]; then
  echo "FAILED: the group-signal case did not find the watchdog among its targets (${targets[*]})"
  cat "$work/group.txt"; fails=$((fails + 1))
elif [ "$s" = 1 ] && grep -q "timed out after 3 s" "$work/group.txt"; then
  echo "ok: a signal to the script's process group leaves its watchdog running"
else
  echo "FAILED: a signal to the script's process group stopped its watchdog (exit $s, want 1 and a timeout at 3 s)"
  cat "$work/group.txt"; fails=$((fails + 1))
fi
gone_ "the run whose watchdog got the group's signals" "$work/hang9.pid" "$work/hang9"
# A signal before the run's leader has written its session down: a ps that takes 3 s to
# give a session keeps the file empty. The script must still stop the run, so the fake
# never starts.
mkdir -p "$work/shim"
real_ps="$(command -v ps)"
cat > "$work/shim/ps" <<SHIM
#!/bin/bash
if [ "\$1 \$2" = "-o sid=" ]; then sleep 3; fi
exec $real_ps "\$@"
SHIM
chmod +x "$work/shim/ps"
HANG_PID="$work/hang7.pid" HANG_DIR="$work/hang7" PATH="$work/shim:$PATH" E2E_TIMEOUT=300 OUTER=1 \
  case_ "a run stopped before its session was written down fails" hang 143 "FAKE RUN SCRIPT"
sleep 4 # past the slow ps: a run left running would have started the fake by then
if [ -s "$work/hang7.pid" ]; then
  echo "FAILED: a signal before the run's session was written down left the run running"; fails=$((fails + 1))
else
  echo "ok: a signal before the run's session was written down stopped the run"
fi
# Two signals, the second while the script waits for the session to empty (the fake's
# EXIT trap takes a second): the cleanup must still run to its end, and remove the
# script's own temporary folders (here under tmp4).
mkdir -p "$work/tmp4"
HANG_PID="$work/hang4.pid" HANG_DIR="$work/hang4" FAKE=slowhang E2E_ASSIGNTEST="$work/fake.sh" E2E_TIMEOUT=300 TMPDIR="$work/tmp4" \
  timeout -k 30 60 bash tools/e2e_assign.sh > "$work/twice.txt" 2>&1 &
twice=$!
sleep 2
pkill -TERM -P "$twice" -x bash
sleep 0.5
pkill -TERM -P "$twice" -x bash
wait "$twice"
echo "exit $?" >> "$work/twice.txt"
if ! grep -q "^exit 143$" "$work/twice.txt"; then
  echo "FAILED: a run stopped by two signals fails"; cat "$work/twice.txt"; fails=$((fails + 1))
elif [ -n "$(ls -A "$work/tmp4")" ]; then
  echo "FAILED: a second signal cut the cleanup short"; ls -A "$work/tmp4"; fails=$((fails + 1))
else
  echo "ok: a run stopped by two signals fails, and its cleanup ran to its end"
fi
gone_ "the run stopped by two signals" "$work/hang4.pid" "$work/hang4"
HANG_PID="$work/hang5.pid" case_ "a run that left a process running is reported" leftover 0 "still running: stopping them"
gone_ "the run that left a process" "$work/hang5.pid" "$work/no-folder"
mkdir -p "$work/keep" && touch "$work/keep/old"
E2E_KEEP="$work/keep" case_ "a keep directory that is not empty is refused" good 2 "is not empty"
E2E_TIMEOUT=3s case_ "a limit that is not a whole number is refused" good 2 "not a whole number"
# By its limit, the session number of a killed script's run may be another session's, so
# the watchdog must then leave it alone: here the run's own fake shows that it did.
mkdir -p "$work/tmp"
HANG_PID="$work/hang3.pid" HANG_DIR="$work/hang3" FAKE=hang E2E_ASSIGNTEST="$work/fake.sh" E2E_TIMEOUT=2 TMPDIR="$work/tmp" \
  bash tools/e2e_assign.sh > "$work/orphan.txt" 2>&1 & # bounded: it is killed after 1 s
killed=$!
sleep 1
kill -KILL "$killed"
sleep 5 # the watchdog's limit is 2 s
if [ ! -s "$work/hang3.pid" ]; then
  echo "FAILED: the orphaned watchdog's run never started"; cat "$work/orphan.txt"; fails=$((fails + 1))
elif [ -n "$(find "$work/tmp" -name timedout)" ] || ! kill -0 "$(cat "$work/hang3.pid")" 2> /dev/null; then
  echo "FAILED: a watchdog that outlived its script stopped the run"; cat "$work/orphan.txt"; fails=$((fails + 1))
else
  echo "ok: a watchdog that outlived its script stopped nothing"
fi
kill "$(cat "$work/hang3.pid")" 2> /dev/null

[ "$fails" = 0 ] || { echo "$fails case(s) failed"; exit 1; }
echo "all cases passed"
