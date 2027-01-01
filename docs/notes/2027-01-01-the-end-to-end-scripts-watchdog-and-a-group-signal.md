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
every local run. By the flake rule I did not retry it. The fix goes in its own PR from
`main`, and #21 waits for it.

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
1 s): what matters is what happens at the moment it arrives.

### The cause

Sweeps 3 and 4 recorded the process tree of any run still going 2.5 s after the signal,
and sweep 4 traced the script (`set -x`, with a timestamp and the shell's PID on each
line). In every hung run:

- The script was in the kernel's `do_wait`, with HUP, INT, QUIT and TERM ignored. It had
  taken its TERM trap, which ignores them first.
- Its only child was the run. The watchdog was gone, reaped, not even a zombie.
- The trace ended at `wait <watchdog>` in `stop_watchdog`, the first step of the cleanup,
  after `pkill -P` and `kill` of the watchdog had found nothing to stop.

GNU timeout sends its signal to the script and then to the script's whole process group.
The watchdog is in that group, and a subshell does not keep its parent's traps, so the
signal killed it and its `sleep`. The same signal's trap took the script out of its
`wait` for the run. When the two came at the same moment, bash reaped the watchdog but
kept no record of its exit. Its `wait` for the watchdog then waited on, and the only
child left to end was the run. The cleanup never reached `stop_session`, so the run went
on.

What the trees and traces show: the watchdog was gone, and the wait for it did not
return. How bash lost the exit status inside its `wait` builtin is my reading of that,
not shown: the AI tool did not trace bash itself.

By the same reading, the test's other SIGTERM case (the run stopped by a signal at 3 s)
has the same exposure, though no run has shown it there; the sweeps ran only the slow-ps
case. The SIGQUIT case does not, because bash's background subshells ignore SIGINT and
SIGQUIT, so the group's SIGQUIT left the watchdog alone. Why CI hit it in the slow-ps
case and not the other is not known.

### The fix

The watchdog now ignores the four signals the script traps, with `trap '' TERM INT HUP
QUIT` as its first command. Its `sleep` inherits the ignored signals. A signal to the
group no longer ends it, so no child of the script ends at the moment its trap runs. The
cleanup stops the watchdog with SIGKILL (`pkill -KILL -P` for its children, `kill -KILL`
for itself), since the other signals no longer reach it. Its wait for the watchdog now
runs only after the script ignores those signals too, so nothing can interrupt it.

A new case of `tools/test_e2e_assign.sh` does what timeout's group signal does, but
without the timing. It sends HUP, INT, QUIT and TERM to every process of the script's
process group except timeout and the script, and requires the watchdog to still stop the
run at its 3 s limit. With `main`'s script the case fails (exit 124: the watchdog died,
so the run went on until the outer limit). A second new check covers the cleanup's
SIGKILL: a run that passes must leave no process of the script's process group once the
script has exited. With `pkill -P` sending SIGTERM as before, the watchdog's sleep, which
now ignores it, would be left for the whole limit, and the check fails. With the fix, all
26 checks pass. The same 400-run sweep as sweep 3, on the fixed commit, is in the PR's
spec check.

### Left as it is

In the timed-out path, the script's wait for a watchdog that is stopping the session can
still be interrupted by a signal. That leaves a window: if the watchdog ended at that
same moment, the same loss could happen. It takes a signal at the moment the watchdog
ends on its own, which the tests never make and no run has shown ("anticipated, not yet
encountered").
