## 2027-01-01: the failover, measured at production's timing (#66), decided before the runs

An AI tool wrote this change and these notes; I have not reviewed them. They are dated by
their last revision (UTC). The rules below were written before any run of the
measurement, and no number had been seen when they were written.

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
  tick, production's 100 ms, still at 10 ticks. It then runs only the good case ("leader
  killed"). The three known-bad cases check the test's checks, and CI runs them at the
  test tick. Unset, nothing changes: CI and every other run use the 250 ms tick. Any other
  value is refused.
- The wait after the kill follows the tick: 6.9 s at 100 ms, 12.9 s at 250 ms (two of the
  longest election timeouts, one stall as long as the worst seen on CI, and 2 s).
- The test's saved report now names the tick and the election ticks. It also records
  the stopped follower's catch-up: when it restarted, each snapshot it said it installed
  (its time and index), and when it answered its first write, which it does only once it
  has caught up. All are timed from the kill. The follower is restarted, and catches up,
  while the load runs before the kill, so these times are mostly negative; the catch-up
  chart times them from the restart instead.
- `bench/failover.sh` makes the runs. It follows `bench/phase1.sh`'s rules: only from a
  clean HEAD on `main`, the same lock (so the two never run together), at least 3 GB of
  memory before each run, the load average logged, each run made at most once per commit.
  It builds the test binary once and pins each run to CPUs 0-7.
- `bench/summarize_failover.py` applies the rules below. `bench/plot_failover.py` draws
  the two Phase 1 charts from the drawn run: the failover timeline, and the snapshot
  catch-up, which shows the follower's restart, installs and first answered write over
  the writes the group answered meanwhile.

### The rules

- **Runs:** 10, one at a time, each against a fresh three-replica group that the test
  starts. The four clients, the stopped follower that catches up from a snapshot, and
  the snapshot settings (a snapshot every 20 entries, 100 kept) are the failure test's
  own, so that the catch-up by snapshot still happens in every run. Only the tick is
  production's.
- **A run counts** only if the test ended with exit 0, its checks found no problem, it
  names a 100 ms tick and 10 election ticks, and its folder holds the commit and the
  machine. Nothing is reported if the runs come from more than one commit or machine
  set-up.
- **Writable again** is the time from the kill to the end of the first write started
  after the kill that the group answered with a result (the test's `FirstAnswered`).
- **The target is met** only if all 10 runs count and each one's time to writable again
  is under 2 s. The summary also says whether every client could write again within 2 s
  (`Unavailable`, the longest of the clients' times), which is stricter. Neither is a
  median: one run at 2 s or more misses the target.
- **Also reported:** per run and as the median and the longest of the 10, the time to the
  new leader's first line, to writable again, to every client writing again, and the
  longest gap between two answered writes.
- **The run drawn**, in both charts, is the run with the median time to writable again
  (the lower of the two middle runs, the earlier on a tie). The catch-up chart is drawn
  only if that run's follower installed at least one snapshot and answered a write after
  its restart; the failure test already fails a run without an install.
- A try that is not answered within 300 ms is given up and sent to another replica, so a
  client's first write after the kill can end up to 300 ms after the group could answer.
  That is part of what is measured: it is what a client of this group sees.

What I expect, from how the library works (anticipated, not yet encountered): etcd's Raft
library gives each follower an election timeout drawn between 10 and 20 ticks, 1 to 2 s.
The first follower to time out campaigns, and on 127.0.0.1 the votes take milliseconds.
So writable again should mostly come between about 1 and 2 s after the kill, and a run
that misses 2 s is possible.

After the rules were written, the AI tool ran the changed test once at production's tick,
on its own unmerged draft of this change, to see that the mode works: the test passed.
That run is not a result and is not reported: it was not from `main`, not under the
runner, and not one of the 10.

### The known-bad inputs

- `TestFailureTickSetting`: an unset value gives the test tick; "production" gives
  100 ms; "fast", "Production", "100ms" and " production" are refused.
- `bench/test_summarize_failover.py`:
  - runs at the test tick, or at other election ticks, do not count;
  - neither does a run whose checks found a problem, a failed test, a missing commit,
    machine or call file, a malformed commit, or a time that is not a number;
  - one run at 2 s misses the target;
  - a missing run leaves the target unjudged;
  - two commits, or two machines, report nothing.
- `bench/test_failover.sh`, with a fake test binary that refuses to run unless it is asked
  for the good case at production's tick:
  - a failed run and a run at the test tick do not count, and neither does a run with a
    problem;
  - a cut-off run, or a run whose runner was killed, is not made again and does not
    count;
  - too little memory, a tree that is not clean, a tree or HEAD that changes during the
    runs, a commit not on `main`, and the lock held all stop it;
  - a run during which the tree changed is not credited to the commit.
- `bench/check_plot_failover.py` (by hand, since CI's bench job has no matplotlib): the
  charts are not drawn from a summary that does not report in full, if the drawn run no
  longer counts, if its follower installed no snapshot or never answered a write, or if
  it has no calls.
- `TestTheReportRecordsTheTimingAndTheCatchUp`: the saved report must give the tick, the
  election ticks and the catch-up's times, from the kill, as the test was given them.

### Not in this change

- The measurement itself: it runs from `main` after this is merged, on an otherwise idle
  machine, with the sleep check.
- The terminal output that the outline's failover visual pairs with the chart. The tool
  for it, GeoPulse's docs-capture, is not yet in this repository (its self-test's made-up
  values need my decision on the leak scan).
