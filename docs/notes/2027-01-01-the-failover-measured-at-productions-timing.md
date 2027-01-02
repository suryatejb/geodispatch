## 2027-01-01: the failover, measured at production's timing (#66), decided before the runs

An AI tool wrote this change and these notes; I have not reviewed them. They are dated by
their last revision (UTC). The rules below were first written before any run at
production's tick, with no number seen; their revision, which came after one such run's
numbers had been seen, is described under "Runs at production's tick before the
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
  these times are mostly negative; the catch-up chart times them from the restart. The
  installs' times come from the follower's log, which has only the wall clock, so each is
  placed at the restart plus its wall-clock interval from the restart. Every mark, and
  the calls the chart draws, are then on the test's monotonic clock, and only a step of
  the wall clock between the restart and an install would move that install. A test
  checks the placement on its own (`TestAnInstallIsPlacedFromTheRestart`, with a restart
  whose wall time is an hour from its time from the kill). That checks the function,
  not its call: that the report uses it is checked only with clocks that agree, as a
  test can't make the two clocks disagree, so a report that timed the installs from the
  kill directly would still pass every test.
- `bench/failover.sh` makes the runs. It follows `bench/phase1.sh`'s rules: only from a
  clean HEAD on `main`, the same lock (so the two never run together), at least 3 GB of
  memory before each run, each run made at most once per commit. It builds the test
  binary once, with `GOWORK=off`, under `TMPDIR` (by default `/tmp`, on Linux's own disk
  rather than the Windows drive; a `TMPDIR` elsewhere is not refused), checks that the
  tree and HEAD did not change while it built, and pins each run to CPUs 0-7 (it refuses
  a machine with fewer than 8 CPUs installed). Each run's folder records, beside the
  test's report, the run's elapsed time by the wall clock and by the monotonic clock,
  who built the binary, the memory available and where that figure came from, the CPUs
  it was pinned to (the mask asked of `taskset`, in its machine file), and the load
  average before the run. A tree that is not clean includes an untracked file, even one
  a local setting hides from `git status` (not one git ignores, or a tracked file marked
  unchanged). It refuses any build flag in `GOFLAGS` but `-buildvcs` (the race detector,
  say), and any of the Go variables that change a build or a run (`GOWORK`,
  `GOEXPERIMENT`, `CGO_ENABLED`, `GODEBUG`, `GOMAXPROCS`, `GOGC`, `GOMEMLIMIT`) set in the
  environment (not those set with `go env -w`). It also refuses the tests' switch
  `GEODISPATCH_TEST_BATCH` (from #29, which made the failure test's replicas run with
  batching off when it is `off`): the runs measure the replicas batched, as `assignd`
  runs them by default. A signal to it (INT, TERM or HUP, unless it was started with that
  signal ignored, as a background job of a script ignores INT; only TERM is tested)
  stops the run in progress, which then does not count, and every run after it; a run
  left going after its runner was killed with SIGKILL keeps the lock until its 300 s
  timeout ends it. A call fails if its runs count but the
  summary does not report them in full. Its own tests put a fake `go` first on `PATH`
  rather than hand it a binary; their other hooks, a memory figure and the CPUs, are
  refused without `FAILOVER_EVIDENCE`, and a run whose memory figure came from the hook
  does not count.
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
  - the runner built its test binary itself, from the run's commit, and took the memory
    figure from the machine (`/proc/meminfo`);
  - its folder holds the calls (`leader-killed.csv`), the commit and the machine, and its
    four times are non-negative numbers.
- Nothing is reported if the runs come from more than one commit or machine set-up, or
  differ in their settings or their data's file system.
- **Every attempt is listed.** The committed results hold a list of every attempt
  recorded in the evidence folder the call used, at every commit, in the order they
  started, with how many of its runs counted and its verdict, and the reported one
  marked. The list says which folder that was: the default one, or one set by
  `FAILOVER_EVIDENCE`, for the script's tests, whose runs are not a measurement; then
  attempts recorded anywhere else are not listed. The measurement uses the default
  folder, and its list must say so: the script does not enforce that (its tests need
  another folder), so the pull request that commits the results will check the list's
  sentence (see "Not in this change"). A call refused before its first run leaves no
  attempt.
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
  follower installed a snapshot after its restart, at least 500 ms (the test's wait)
  before the test sent its first write, which it answered no earlier than it was sent.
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

**The rules were revised** during the reviews of this change, after the AI tool had read
that one run's numbers: most in the first three full reviews, and two later, each
dated where it is listed below. What counts as writable again, the target and the
number of runs are as first written. Everything else in the revision:

- new conditions for a run to count: its settings and its data's file system recorded,
  the two clocks agreeing, the binary built by the runner from the run's commit, and the
  memory figure from the machine;
- nothing reported if the runs' settings differ;
- the list of every attempt, and which evidence folder it covers;
- what the runner refuses: a build flag in `GOFLAGS`, a Go variable that changes the
  build or the run, an untracked file, fewer than 8 CPUs, and the tests' hooks outside
  the tests; a signal stops the runs; a call fails if the summary does not report in
  full (after the last full review, once #29 was merged into this change, it also
  refuses the tests' switch for batching off);
- the idle-machine rule: the load average recorded before each run, not judged;
- what the catch-up records, and the chart shows: the time the first write was sent,
  beside when it was answered, and the installs only up to that answer; the settings,
  the try timeout and the data's file system in the report;
- the conditions for drawing the charts, the 500 ms wait before the first write among
  them;
- the installs placed on the test's monotonic clock by their interval from the
  restart (after the first three full reviews: the history of the change's planted
  faults puts it in the final-diff reviews; this is inferred, not recorded).

### The known-bad inputs

- `TestFailureTickSetting`: an unset value gives the test tick; "production" gives
  100 ms; "fast", "Production", "100ms" and " production" are refused.
- `TestAMeasurementSkipsOnlyTheKnownBadCases`: a measurement skips the known-bad cases and
  nothing else.
- `TestTheReportRecordsTheTimingAndTheCatchUp`: the saved report must give the timing, the
  settings, the data's file system and the catch-up's times, as the test was given them.
- `TestTheCatchUpKeepsOnlyItsInstalls`: installs before the restart or after the first
  answer are not the catch-up's.
- `TestAnInstallIsPlacedFromTheRestart`: an install is placed by its interval from the
  restart, not by its wall time (the function that places it; a report that did not
  call it would not be caught).
- `bench/test_summarize_failover.py`:
  - runs at the test tick, or at other election ticks, do not count;
  - neither does a run whose checks found a problem, a failed test, a missing commit,
    machine, call file, clocks or setting, a malformed commit, a time that is not a
    number, clocks that disagree, a binary the runner did not build from the run's
    commit, or a memory figure that is not the machine's;
  - one run at 2 s misses the target;
  - a missing run leaves the target unjudged;
  - two commits, two machines, or two sets of settings report nothing;
  - every attempt is listed, in the order they started, with its verdict, the reported
    one marked;
  - the charts are not drawn from a summary that does not report in full or no longer
    matches the runs, nor if the drawn run has no calls, its follower installed no
    snapshot, or one before its restart, or none 500 ms before the first write was
    sent, or never answered, or the sending time is missing, or its catch-up is
    malformed.
- `bench/test_failover.sh`, with a fake `go` whose test binary refuses to run unless it is
  asked for the good case at production's tick, and a fake `cmd.exe` that answers nothing,
  so that no case can find the real evidence folder (the script's hooks, the failure
  test's tick, output and batching switches, and the Go variables are unset first,
  whatever the caller's shell has):
  - a failed run and a run at the test tick do not count, and neither does a run with a
    problem;
  - a cut-off run, or a run whose runner was killed, is not made again and does not
    count;
  - a signal to the runner stops the run in progress at once, and no later run starts;
  - too little memory, a tree that is not clean (an untracked file hidden from
    `git status` included), a tree or HEAD that changes during the runs, a commit not on
    `main`, the lock held, a build flag in `GOFLAGS`, `GOGC` or `GOWORK` set, a machine
    with fewer than 8 CPUs, and the memory or CPUs hook set outside the tests all stop
    it, and a call refused before its first run leaves no attempt;
  - runs that count on their own but not together (one with other settings) fail the
    call;
  - the fake test binary refuses to run outside `cmd/assignd`, where go test runs the
    real one;
  - the tests' switch for batching off, set in the caller's shell, is refused before
    any run (the case `batchmode`); since #89, the fake test binary also refuses to run
    with it set, and records each refusal, and the test fails at its end if any run was
    refused, so a runner that set it on its own run line fails the test, even in a case
    that expects failed runs (anticipated from the test's code; the planted fault that
    sets it, run on the commit that merges, is to show it);
  - a relative evidence folder is taken from the repository's root, not from the folder
    the script is called from or from `cmd/assignd` (since #89, the case calls it from
    `cmd/`; before, it called it from the root, and said the folder was taken from where
    the script was called, which the runner does not do);
  - a data folder a run leaves in the home folder is listed;
  - runs whose memory figure came from the tests' hook do not count;
  - without `FAILOVER_EVIDENCE` outside WSL, nothing is written;
  - a killed call's work folder is listed by the next call;
  - a run during which the tree changed is not credited to the commit;
  - a tree that changes while the binary is built stops it, and each run records who
    built the binary;
  - an attempt at a second commit is listed after the first, and marked as the one
    reported, and the list says it covers a folder set by `FAILOVER_EVIDENCE`.
- `bench/check_plot_failover.py` (by hand, since CI's bench job has no matplotlib): both
  charts are drawn, the timeline says each bar is one try, the catch-up chart marks the
  first write sent and the first write answered and never calls the answer the
  catch-up's end, and the captions take the settings from the report.

### Not in this change

- The measurement itself: it runs from `main` after this is merged, on an otherwise idle
  machine, with the sleep check. Before it, the evidence folder is checked for
  `phase1-failover-results` left by anything but a measurement. The pull request that
  commits its results adds a CI check that the committed summary is what the committed
  run files give, as the baseline's has.
- The time to the new leader's line is by the wall clock (the line's time is from a log,
  so the interval from the kill is taken on the wall clock), while the other times on the
  timeline are by the monotonic clock. That predates this change; it is open as
  [#79](https://github.com/suryatejb/geodispatch/issues/79).
- The results pull request's CI check also requires `attempts.md` to say it covers the
  default evidence folder.
- A signal after the last run, while the results are copied into the repository, can
  leave a partial copy there, without its summary or its list of attempts; the results
  pull request's checks of the summary and of the list would fail on such a copy.
- The terminal output that the outline's failover visual pairs with the chart. The tool
  for it, GeoPulse's docs-capture, is not yet in this repository (its self-test's made-up
  values need my decision on the leak scan).
