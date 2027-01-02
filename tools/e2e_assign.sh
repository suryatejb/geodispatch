#!/usr/bin/env bash
# The end-to-end test of assignments: one short, bounded assignload run against a real
# three-replica assignd group on this machine (tools/assigntest.sh, which builds both
# from this checkout), then tools/e2e_check.py on its result: that the run counts and
# that every check assignload makes ran. CI runs it on every push.
#
#   bash tools/e2e_assign.sh
#
# The run: 50 assigns a second for 15 s (5 s of warm-up), 200 vehicles, at most 64 in
# flight, evenly spaced, seed 1. The replicas run at the test clusters' timing, 50 ticks
# of 40 ms, not production's 10 of 100 ms, so that a stall of a shared CI runner can't
# start an election during the run (an election makes the run invalid; see the notes on
# the test clusters' timing). It is a check that the pieces work together, not a
# measurement: its numbers are not reported.
#
# Environment (defaults for a machine with at least four CPUs, as CI's runners have):
#   E2E_REPLICA_CPUS  three CPU lists of two CPUs each (default "0-1 2-3 0-1")
#   E2E_LOADGEN_CPUS  CPUs for assignload (default "2-3")
#   E2E_KEEP          a directory, new or empty, to copy the result and the replicas'
#                     logs into
#   E2E_TIMEOUT       the run's limit in seconds, a whole number from 1 to 999999
#                     (default 480)
#   E2E_ASSIGNTEST    for this script's own test only (tools/test_e2e_assign.sh): the
#                     run script to call in place of tools/assigntest.sh; the script then
#                     says, first, that the run is not real
#
# Exit status: 0 if the run ended cleanly and passed every check; otherwise not 0, with
# the reason on stderr. The run script runs in a session of its own. At the limit, or when
# this script exits for any reason, a signal included, every process left in that session
# is stopped: first with SIGTERM, so that tools/assigntest.sh's own EXIT trap stops its
# replicas and removes its folders, then, after up to 10 s, with SIGKILL for anything left.
# (tools/assigntest.sh starts its processes under timeouts, each in a process group of its
# own, so stopping one process group would not reach them.) A signal in the run's first
# moments, before the run's leader has written its session down, waits up to 1 s for it,
# then takes the run's PID, which is the session's ID once the run has called setsid. The
# exception: if this script is killed with SIGKILL, which no trap can catch, the run goes
# on until its own timeouts end it, and the watchdog then stops nothing (it waits out its
# limit, ignoring TERM, INT, HUP and QUIT, then sees it was orphaned and exits).
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
[ "$(nproc)" -ge 4 ] || { echo "e2e_assign.sh: needs at least 4 CPUs, has $(nproc)" >&2; exit 2; }
if [ -n "${E2E_ASSIGNTEST:-}" ]; then
  echo "e2e_assign.sh: FAKE RUN SCRIPT $E2E_ASSIGNTEST: this is a test of this script, not a real run" >&2
fi
if [ -n "${E2E_KEEP:-}" ] && [ -e "$E2E_KEEP" ] && [ -n "$(ls -A "$E2E_KEEP")" ]; then
  echo "e2e_assign.sh: E2E_KEEP ($E2E_KEEP) is not empty: it would mix runs" >&2
  exit 2
fi
limit="${E2E_TIMEOUT:-480}"
[[ "$limit" =~ ^[1-9][0-9]{0,5}$ ]] || { echo "e2e_assign.sh: E2E_TIMEOUT ($limit) is not a whole number of seconds from 1 to 999999" >&2; exit 2; }
out="$(mktemp -d)"
ctl="$(mktemp -d)"
sid="" run="" watchdog="" stopped="" wake=""
session_id() { # the run's session: the ID its leader wrote, or, until then, its PID
  # (started with & by a shell without job control, the run is not a process group leader,
  # so setsid does not fork, and the session's ID is the run's PID)
  local n=0
  run="${run:-${!:-}}" # $! is the run's PID from its fork on, also before run=$! ran
  # The leader writes its session first thing: wait for it, up to 1 s, rather than take
  # the PID for a session the run may not have made yet.
  if [ -z "$sid" ] && [ -n "$run" ] && kill -0 "$run" 2> /dev/null; then
    while [ ! -s "$ctl/sid" ] && [ "$n" -lt 20 ]; do sleep 0.05; n=$((n + 1)); done
  fi
  if [ -z "$sid" ] && [ -s "$ctl/sid" ]; then sid="$(tr -d ' ' < "$ctl/sid")"; fi
  if [ -z "$sid" ] && [ -n "$run" ]; then sid="$run"; fi
}
stop_session() { # every process left in the run's session: SIGTERM, then SIGKILL
  local waited=0
  [ -z "$stopped" ] || return 0 # once empty, the session's number may be reused
  session_id
  [ -n "$sid" ] || return 0
  if ! pkill -TERM -s "$sid" 2>/dev/null; then stopped=1; return 0; fi
  while [ "$waited" -lt 50 ]; do # 50 times 0.2 s
    if ! pgrep -s "$sid" > /dev/null; then stopped=1; return 0; fi
    sleep 0.2
    waited=$((waited + 1))
  done
  echo "e2e_assign.sh: processes of the run were left after SIGTERM for 10 s: SIGKILL" >&2
  pkill -KILL -s "$sid" 2>/dev/null || true
  stopped=1
}
stop_watchdog() { # once: the watchdog is woken through its FIFO, not signalled, and waited for
  local w="$watchdog"
  # The wake needs no PID: it is written whenever the FIFO is open, also for a watchdog
  # forked just before a signal's trap ran, before watchdog=$! could record it.
  if [ -n "$wake" ]; then
    echo stop >&7 # into the FIFO this script holds open: never blocks, and is never lost
    wake="" # after the write: a trap between the two writes it again, which is harmless
  fi
  [ -n "$w" ] || return 0
  # Cleared before the wait: a wait cut short by a signal's trap is not made again, since
  # bash may then have lost the watchdog's exit status (see the watchdog).
  watchdog=""
  # A watchdog that timed out is stopping the session: it is let finish, and its stop is
  # the stop (once it has emptied the session, the session's number may be reused).
  if [ -e "$ctl/timedout" ]; then stopped=1; fi
  # Woken, it exits 0 with no notice; stderr is left open, so that a watchdog ended by a
  # signal shows in the log (the script's test checks that a passing run has no notice).
  wait "$w" || true
  # Timed out after the check above (its limit passed as the run ended): the watchdog,
  # waited for to its end, has emptied the session, whose number may be reused from now on.
  if [ -e "$ctl/timedout" ]; then stopped=1; fi
}
cleanup() {
  # A second signal must not cut the cleanup short: GNU timeout, for one, sends SIGTERM both
  # to this script and to its process group.
  trap '' TERM INT HUP QUIT
  stop_watchdog
  # A watchdog that timed out while a wait for it was cut short: its stop is the stop.
  if [ -e "$ctl/timedout" ]; then stopped=1; fi
  stop_session
  rm -rf "$out" "$ctl"
}
trap cleanup EXIT
# A signal ends the script through its EXIT trap, with the usual exit status; the first
# thing each trap does is ignore further signals, so that none can end the EXIT trap early.
trap 'trap "" TERM INT HUP QUIT; exit 129' HUP
trap 'trap "" TERM INT HUP QUIT; exit 130' INT
trap 'trap "" TERM INT HUP QUIT; exit 131' QUIT
trap 'trap "" TERM INT HUP QUIT; exit 143' TERM
status=0
# setsid: the run script leads a new session, whose id it writes down first.
GEODISPATCH_EVIDENCE="$out" REPLICA_CPUS="${E2E_REPLICA_CPUS:-0-1 2-3 0-1}" LOADGEN_CPUS="${E2E_LOADGEN_CPUS:-2-3}" \
  SERVER_FLAGS="-tick 40ms -election-ticks 50" \
  setsid bash -c "ps -o sid= -p \$\$ > \"\$0\"; exec \"\$@\"" "$ctl/sid" \
  bash "${E2E_ASSIGNTEST:-tools/assigntest.sh}" e2e -duration 15s -warmup 5s -rate 50 -vehicles 200 \
  -max-in-flight 64 -arrivals even -seed 1 &
run=$!
# The watchdog acts only while this script is its parent: if the script was killed before
# its trap could stop the watchdog, the watchdog is reparented, and the session number may
# by then be another session's. It ignores the signals this script traps, and this script
# waits for the run only once the watchdog says so (the file armed): a signal sent to this
# script's process group (GNU timeout sends one) must not end the watchdog at the moment the
# same signal's trap takes this script out of its wait for the run. When both happened at
# once, the watchdog was gone, but the cleanup's wait for it blocked until the run ended,
# and the run went on (once in CI; 1 to 3 runs in 100 under load in the AI tool's local
# sweeps of the signal's timing): bash appears to have lost the watchdog's exit status (the AI tool's
# reading; see the notes). The watchdog waits in a builtin read on
# its FIFO, with no process of its own, and the cleanup wakes it there: it ends by itself,
# with no signal and no "Killed" or "Terminated" notice in the log. This script holds the
# FIFO open (fd 7, opened after the run started, so the run does not inherit it): a wake
# written before the watchdog reads waits in the FIFO, where a FIFO open nowhere would drop it.
mkfifo "$ctl/wake"
exec 7<> "$ctl/wake"
wake=1
(
  trap '' TERM INT HUP QUIT
  : > "$ctl/armed"
  me=$BASHPID # here, not inside $( ), where BASHPID is that subshell's own
  r=0
  read -r -t "$limit" -u 7 _ || r=$?
  [ "$r" != 0 ] || exit 0 # woken by the cleanup
  if [ "$r" -le 128 ]; then # not the limit either: said, so that a lost limit shows in the log
    echo "e2e_assign.sh: the watchdog's wait failed (read status $r): the run has no limit" >&2
    exit 0
  fi
  if [ ! -d "$ctl" ] || [ "$(ps -o ppid= -p "$me" 2> /dev/null | tr -d ' ')" != "$$" ]; then exit 0; fi
  touch "$ctl/timedout"
  stop_session
) &
watchdog=$!
n=0 # a foreground wait for the watchdog to ignore the signals (see the watchdog): 500 turns, 5 s at least
while [ ! -e "$ctl/armed" ] && [ "$n" -lt 500 ]; do sleep 0.01; n=$((n + 1)); done
wait "$run" || status=$?
stop_watchdog # before the session is found empty: a watchdog firing later would stop a free number
if [ -e "$ctl/timedout" ]; then
  echo "e2e_assign.sh: the run timed out after ${limit} s; every process in its session was stopped" >&2
  exit 1
fi
session_id
if pgrep -s "$sid" > /dev/null; then
  echo "e2e_assign.sh: the run script ended with processes of its session still running: stopping them" >&2
fi
stop_session
if [ -n "${E2E_KEEP:-}" ]; then
  mkdir -p "$E2E_KEEP"
  cp -R "$out"/. "$E2E_KEEP"/
fi
results=("$out"/*.json)
if [ ! -e "${results[0]}" ]; then
  echo "e2e_assign.sh: the run left no result (tools/assigntest.sh exit status $status)" >&2
  exit 1
fi
[ ${#results[@]} = 1 ] || { echo "e2e_assign.sh: expected one result, found ${#results[@]}" >&2; exit 1; }
# The checks run whatever the exit status, so that every problem is listed.
check=0
python3 tools/e2e_check.py "${results[0]}" "$(git rev-parse HEAD)" || check=$?
if [ "$status" != 0 ]; then
  echo "e2e_assign.sh: tools/assigntest.sh exited with status $status" >&2
  exit 1
fi
[ "$check" = 0 ] || exit 1
echo "e2e_assign.sh: the run counts, and every check ran"
