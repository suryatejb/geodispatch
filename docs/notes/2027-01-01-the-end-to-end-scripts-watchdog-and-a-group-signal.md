## 2027-01-01: the end-to-end script's watchdog and a signal to its group

An AI tool wrote this change and these notes; I have not reviewed them. They are dated by
their last revision (UTC).

### What failed

CI's "End-to-end test of assignments" job failed once, on #21's commit 04fb4b4, which
changes no file that job runs. Two checks of `tools/test_e2e_assign.sh` failed, both from
one case: the slow-ps case, where a `ps` shim takes 3 s to give the run's session, and
GNU timeout sends `tools/e2e_assign.sh` SIGTERM after 1 s. The script should exit with
143 and stop the run. It did neither: it was still there 30 s later, when `timeout -k 30`
killed it (exit 137), and the run went on and started the fake run script, which the
case's second check found. The same case had passed on CI on the commit before and in
every local run. Following my flake rule, the AI tool did not retry it. The fix goes in
its own PR from `main`, and #21 waits for it.

### Reproducing it

The AI tool ran the case on its own on `main` (1ba0c17), on the laptop (WSL 2, 16 CPUs),
with timeout's SIGTERM moved through a range of delays instead of only 1 s. The case's
`-k 30` was shortened to 8 s to keep each run short. Each run took about 4.5 s.

| Sweep | Runs | Signal at | Load | Hung |
| --- | --- | --- | --- | --- |
| 1 | 100, one at a time | 2 to 200 ms | none | 1 (at 40 ms) |
| 2 | 78, one at a time | 30 to 55 ms | none | 0 |
| 3 | 400, four at once on 4 CPUs | 20 to 80 ms | the four streams | 5 |
| 4 | 400, four at once on 4 CPUs, traced | 10 to 150 ms | the four streams | 11 |

Every hung run showed what CI showed: exit 137 after the `-k`, and the run left going.
The signal's delay does not matter much (the hangs came at 17 to 143 ms, and on CI at
1 s): what matters is what happens at the moment it arrives. Over all four sweeps, 17 of
978 runs hung; under load, 1 to 3 in 100.

These are diagnostic runs, not measurements. Sweeps 1 and 2 ran under the sleep check
and were valid. Sweep 3's sleep check wrapped an empty command by mistake, so it does
not cover the streams, and sweep 4 ran without one. Sweep 4 traced a copy of the script
with one line added for the trace, not the committed script.

### The cause

Sweeps 3 and 4 recorded the process tree of any run still going 2.5 s after the signal,
and sweep 4 traced the script (`set -x`, with a timestamp and the shell's PID on each
line). In every hung run of sweeps 3 and 4 (16 runs; sweep 1's one hang had no tree):

- The script was in the kernel's `do_wait`, with HUP, INT, QUIT and TERM ignored. It had
  taken its TERM trap, which ignores them first.
- Its only child was the run. The watchdog was gone, reaped, not even a zombie.
- In sweep 4's 11 traced runs, the trace ended at `wait <watchdog>` in `stop_watchdog`, the first step of the cleanup,
  after `pkill -P` and `kill` of the watchdog had found nothing to stop.

GNU timeout sends its signal to the script and then to the script's whole process group.
The watchdog is in that group, and a subshell does not keep its parent's traps, so the
signal killed it and its `sleep`. The same signal's trap took the script out of its
`wait` for the run. When the two came at the same moment, bash reaped the watchdog but
kept no record of its exit. Its `wait` for the watchdog then waited on, and the only
child left to end was the run. The cleanup never reached `stop_session`, so the run went
on.

What the trees and traces show: the watchdog was gone, and the wait for it did not
return. How bash lost the exit status inside its `wait` builtin is the AI tool's reading
of that, not shown: it did not trace bash itself.

By the same reading, the test's other SIGTERM case (the run stopped by a signal at 3 s)
has the same exposure, though no run has shown it there ("anticipated, not yet
encountered"); the sweeps ran only the slow-ps
case. The SIGQUIT case does not, because bash's background subshells ignore SIGINT and
SIGQUIT, so the group's SIGQUIT left the watchdog alone. Why CI hit it in the slow-ps
case and not the other is not known.

### The fix

Three changes, each closing one way to the hang:

1. **The watchdog ignores the signals.** Its first command is `trap '' TERM INT HUP QUIT`,
   so a signal to the group no longer ends it.
2. **The script waits for the run only once the watchdog ignores them.** The watchdog
   writes a file, `armed`, right after its `trap ''`, and the script polls for it with a
   foreground `sleep 0.01`, for up to 500 turns (5 s at least), before its `wait` for the run. A forked subshell
   keeps the parent's traps' defaults until its first command runs, so without this there
   is a window of some microseconds at the watchdog's start (one trace shows about 60 µs
   between the script's `wait` and the watchdog's first command) in which the group signal
   still kills it. A signal during the poll cannot cause the loss: bash runs the trap after
   the foreground `sleep` ends, and it records the status of any child that ended
   meanwhile. That last point is the AI tool's reading of bash, like the cause.
3. **The watchdog is woken, not signalled, and never waited for twice.** It no longer
   sleeps in a `sleep` process. It waits in bash's builtin `read -t` on a FIFO that the
   script holds open, and the cleanup wakes it by writing to the FIFO. The watchdog then
   ends by itself: no PID is signalled, so none can be a reused one, and no "Killed" or
   "Terminated" notice reaches the log. The wake needs no PID, so it is written whenever
   the FIFO is open, also for a watchdog forked just before a signal's trap ran, before
   `watchdog=$!` could record it. `stop_watchdog` clears its record of the watchdog
   before it waits. A wait cut short by a trap (a signal just as the run ends) is not made
   again from the cleanup, because bash may have lost that status too.

The new cases of `tools/test_e2e_assign.sh`:

- **The group signal, without the timing.** HUP, INT, QUIT and TERM go to every process of
  the script's process group except timeout and the script, and the case fails if there
  was none. The watchdog must still stop the run at its 3 s limit. With `main`'s script
  this case fails.
- **None of the script's own processes left.** A run that passes must leave no process of
  the script's process group once the script has exited. Its planted fault makes the
  woken watchdog leave a `sleep 30` behind (which inherits the ignored signals), and the
  check fails.
- **The notice check** now looks for "Killed" as well as "Terminated". The cleanup's wait
  for the watchdog no longer sends its stderr to `/dev/null`, so a watchdog ended by a
  signal shows in the log. With the watchdog stopped by SIGKILL instead of woken, the check
  fails. (With the redirect kept, it did not: bash prints the notice from that wait.)

The AI tool ran these checks. The planted faults are to run on the PR's final commit, after
this note is committed; their result is in the PR's spec check. It also ran sweep 3's
400 runs again on three versions of the fix, with four streams on 4 CPUs and the sleep
check valid each time: none of 400 hung on the first (7d224ed, the watchdog stopped by
SIGKILL; CPUs 0-3), none of 400 on the second (a1e3924, woken through the FIFO; CPUs
12-15), and none of 400 on the third (5c041bd, the wake written without a PID; CPUs 12-15).
It ran the same sweep on a fourth version, 94258b2 (CPUs 12-15): none of 400 hung. The
version this note is committed with changes the script again, after the last full
review. Its sweep is to run after this note is committed, and its result is in the PR's
spec check.

### Left as it is

- **A wait cut short in the timed-out path.** If a signal's trap cuts short the script's
  wait for a watchdog that is still stopping the session after the limit, the cleanup
  does not wait for it again. If the watchdog has written `timedout` by the time the
  cleanup runs, the cleanup stops nothing itself (the cleanup checks for that file too:
  the watchdog's stop is the stop), and the script exits with the signal's status while
  the watchdog, now orphaned, finishes stopping the session: the run's processes can
  outlive the script by up to about 10 s. If the watchdog is past its wait but has not
  yet written the file (its limit passed just as the run ended), the cleanup's own
  `stop_session` runs beside the watchdog's and may find the session already empty; if
  the session's number were reused in that moment, it could signal another session. Both
  take a signal during a timed-out stop, and no run has shown either ("anticipated, not
  yet encountered"). Without a signal, the same late timeout is handled: the script waits
  for the watchdog to its end and then notes its stop.
- **A failed wait in the watchdog.** If the watchdog's `read` ends with an error instead
  of a wake or its limit, the run has no limit. The watchdog then says so on stderr
  before it exits, so the log shows it. `E2E_TIMEOUT` is now at most 999999 s, so that
  bash's `read -t` always takes the limit.
- **An unarmed watchdog after the poll.** If the watchdog has not written `armed` within
  the poll's 500 turns (5 s at least),
  the script waits for the run anyway, and the start window is open again. No run has
  come near it (the watchdog arms within milliseconds); this too is "anticipated, not yet
  encountered".
- **The run's own start.** The run is in the script's process group until it calls
  `setsid`, so a group signal in that moment kills it, and bash may lose its status in
  the same way. Nothing waits for the run after the script's trap, so that loss cannot
  hang the cleanup.
- **An orphaned watchdog.** If the script is killed with SIGKILL, the orphaned watchdog
  now ignores TERM, INT, HUP and QUIT for the rest of its limit. It stops nothing, because it
  sees that it was orphaned.
