## 2027-01-01: the failover, measured at production's timing (#66), decided before the runs

An AI tool wrote this change and these notes; I have not reviewed them. They are dated by
their last revision (UTC). The rules below were first written before any run at
production's tick, with no number seen; their one revision, which came after one such
run's numbers had been seen, is described under "Runs at production's tick before the
measurement". All of them come before the measurement's runs.

### Why

The failure test (`TestFailureLeaderKilledUnderLoad`, #21) is the only code that measures
how long the group takes to be writable again after its leader is killed. CI runs it at
production's 10 election ticks, but at a 250 ms tick, so that the worst stall seen on CI's
runners can't end a leadership on its own (#42, #49). At that tick a follower waits at
least about 2 s before it campaigns, so its numbers can't be compared with the outline's
target: **the affected shard writable again within 2 s**, which is for production's 10
ticks of 100 ms (#66).

### What changes

- `GEODISPATCH_FAILURE_TICK=production` runs the failure test at `assignd`'s own default
  tick, production's 100 ms, still at 10 ticks. It then skips the known-bad cases, which
  check the test's checks and which CI runs at the test tick. They are skipped, not left
  out, so a run of the tests with the variable set shows the skips, and CI's gate fails
  on any skip. Unset, nothing changes: CI and every other run use the 250 ms tick. Any
  other value is refused.
- The wait after the kill follows the tick: 6.9 s at 100 ms, 12.9 s at 250 ms (two of the
  longest election timeouts, one stall as long as the worst seen on CI, and 2 s).
- The test's saved report now names the tick, the election ticks, the snapshot settings,
  the try timeout, and the file system the replicas' data was on. It also records the
  stopped follower's catch-up: when it restarted, each snapshot it said it installed up
  to its first answered write (time and index), when the test sent that write, and when
  it was answered. The follower answers a write only once it has caught up, so the answer
  marks the latest the catch-up can have ended, not when it ended: the test sends the
  write only after it has seen the install and waited 500 ms more. All are timed from the
  kill. The follower restarts and catches up while the load runs before the kill, so
  these times are mostly negative; the catch-up chart times them from the restart.
- `bench/failover.sh` makes the runs. It follows `bench/phase1.sh`'s rules: only from a
  clean HEAD on `main`, the same lock (so the two never run together), at least 3 GB of
  memory before each run, each run made at most once per commit. It builds the test
  binary once, on Linux's own disk rather than the Windows drive, checks that the tree
  and HEAD did not change while it built, and pins each run to CPUs 0-7. Each run's
  folder records, beside the test's report, the run's elapsed time by the wall clock and
  by the monotonic clock, who built the binary, and the load average before the run. The
  test hooks it has for its own tests are refused outside them.
- `bench/summarize_failover.py` applies the rules below, says what the charts may be
  drawn from, and lists every attempt. `bench/plot_failover.py` draws the two Phase 1
  charts from the drawn run: the failover timeline, and the snapshot catch-up, which shows
  the follower's restart, installs, first write sent and first write answered over the
  writes the group answered meanwhile. Every measured number and setting in them comes
  from the saved run files.

### The rules

- **Runs:** 10, one at a time, each against a fresh three-replica group that the test
  starts. The four clients, the stopped follower that catches up from a snapshot, and
  the snapshot settings (a snapshot every 20 entries, 100 kept) are the failure test's
  own, so that the catch-up by snapshot still happens in every run. Only the tick is
  production's.
- **A run counts** only if:
  - the test ended with exit 0, and its checks found no problem;
  - it names a 100 ms tick and 10 election ticks, and records its settings and its data's
    file system;
  - its elapsed times by the wall clock and by the monotonic clock agree within 2 s (a
    sleep of the machine shows as a gap between them);
  - its folder holds the calls (`leader-killed.csv`), the commit and the machine, and its
    four times are non-negative numbers.
- Nothing is reported if the runs come from more than one commit or machine set-up.
- **Every attempt is listed.** The committed results hold a list of every attempt, at
  every commit, with how many of its runs counted and its verdict, so the reported one
  can't hide an earlier one.
- **Writable again** is the time from the kill to the end of the first write started
  after the kill that the group answered with a result (the test's `FirstAnswered`).
- **The target is met** only if all 10 runs count and each one's time to writable again
  is under 2 s. The summary also says whether every client could write again within 2 s
  (`Unavailable`, the longest of the clients' times), which is stricter. Neither is a
  median: one run at 2 s or more misses the target.
- **Also reported:** per run and as the median and the longest of the 10, the time to the
  new leader's first line, to writable again, to every client writing again, and the
  longest gap between two answered writes.
- **The run drawn**, in both charts, is the lower of the two middle runs by time to
  writable again (the earlier on a tie). The charts are drawn only if the summary reports
  in full and still matches the runs, and the drawn run counts, has calls, and its
  follower installed a snapshot after its restart and before the test sent its first
  write, which it answered no earlier than it was sent.
- **Idle machine:** the call is made with nothing else running, under the sleep check,
  and the load average before each run is recorded. It is not judged: I set no threshold.
- A try that is not answered within 300 ms is given up and sent to another replica, so a
  client's first write after the kill can end up to 300 ms after the group could answer.
  That is part of what is measured: it is what a client of this group sees.

What I expect, from how the library works (anticipated, not yet encountered): etcd's Raft
library gives each follower an election timeout drawn between 10 and 20 ticks, 1 to 2 s.
The first follower to time out campaigns, and on 127.0.0.1 the votes take milliseconds.
So writable again should mostly come between about 1 and 2 s after the kill, and a run
that misses 2 s is possible. This paragraph was written with the first rules, before any
run at production's tick.

### Runs at production's tick before the measurement

None of these is a result, and none of their numbers appears in a result. They were not
from `main`, not under the runner, and not among the 10.

- The AI tool ran the changed test once on its unmerged draft, to see that the mode
  works. It passed, and the AI tool read its numbers.
- The planted faults' runs include the test at production's tick: once unplanted as a
  baseline, and three times under the fault that starts the replicas at the test's tick,
  where it fails before it measures anything. That was once on the draft, as a trial,
  and it is again on the commit that merges, for the gate.

**The rules were revised** after the first review of this change, after the AI tool had
read that one run's numbers. The revision only adds conditions for a run to count (the
settings, the clocks), the list of every attempt, and conditions for drawing the charts.
What is measured, what counts as writable again, and the target are as first written.

### The known-bad inputs

- `TestFailureTickSetting`: an unset value gives the test tick; "production" gives
  100 ms; "fast", "Production", "100ms" and " production" are refused.
- `TestAMeasurementSkipsOnlyTheKnownBadCases`: a measurement skips the known-bad cases and
  nothing else.
- `TestTheReportRecordsTheTimingAndTheCatchUp`: the saved report must give the timing, the
  settings, the data's file system and the catch-up's times, as the test was given them.
- `TestTheCatchUpKeepsOnlyItsInstalls`: installs before the restart or after the first
  answer are not the catch-up's.
- `bench/test_summarize_failover.py`:
  - runs at the test tick, or at other election ticks, do not count;
  - neither does a run whose checks found a problem, a failed test, a missing commit,
    machine, call file, clocks or setting, a malformed commit, a time that is not a
    number, or clocks that disagree;
  - one run at 2 s misses the target;
  - a missing run leaves the target unjudged;
  - two commits, or two machines, report nothing;
  - every attempt is listed with its verdict;
  - the charts are not drawn from a summary that does not report in full or no longer
    matches the runs, nor if the drawn run has no calls, its follower installed no
    snapshot, or none before the first write was sent, or a malformed one, or never
    answered, or the sending time is missing.
- `bench/test_failover.sh`, with a fake test binary that refuses to run unless it is asked
  for the good case at production's tick:
  - a failed run and a run at the test tick do not count, and neither does a run with a
    problem;
  - a cut-off run, or a run whose runner was killed, is not made again and does not
    count;
  - too little memory, a tree that is not clean, a tree or HEAD that changes during the
    runs, a commit not on `main`, the lock held, and a test hook set outside the tests
    all stop it;
  - a run during which the tree changed is not credited to the commit;
  - a tree that changes while the binary is built stops it, and each run records who
    built the binary;
  - an attempt at a second commit is listed beside the first.
- `bench/check_plot_failover.py` (by hand, since CI's bench job has no matplotlib): both
  charts are drawn, the catch-up chart marks the write sent and the write answered and
  never calls the answer the catch-up's end, and the captions take the settings from the
  report.

### Not in this change

- The measurement itself: it runs from `main` after this is merged, on an otherwise idle
  machine, with the sleep check.
- The terminal output that the outline's failover visual pairs with the chart. The tool
  for it, GeoPulse's docs-capture, is not yet in this repository (its self-test's made-up
  values need my decision on the leak scan).
