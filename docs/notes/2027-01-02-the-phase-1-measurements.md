## 2027-01-02: the Phase 1 measurements, and a target not met

An AI tool ran the measurements and every check listed here, and wrote this change and
these notes; I have not reviewed them. The numbers and how they were made are in
[the results](../results.md#commit-latency-assignments-per-second-and-snapshot-time);
this entry records the run itself, what the AI tool decided, and what is not known yet.

### The run

- `bench/phase1.sh` from `main` at 51ca73f, in a fresh clone in WSL, started at
  23:57:56 UTC on 2027-01-01 and took 35 minutes (the maximum resident set size
  `/usr/bin/time -v` reported for the call was 2,372,260 kB). The sleep check (`tools/timed.sh`)
  said VALID. Before it, WSL had 6,426 MiB available and a load average of 0.07.
- Not quite an idle machine: while it ran, the AI tool worked on Windows. It ran git
  commands, CI watches that poll once a minute, and, between 23:59 and 00:00 UTC (the second or
  third run: batching on at 500 or at 1,000 a second, run 1), a two-second Python self-test of another pull request. It ran nothing in WSL.
- The script ended with exit 1, as it should when runs do not count: 12 of the 24 runs
  count. It copied the run files into its clone's `bench/results/phase1`, and the AI tool
  copied them from there into the evidence folder at once (rule change 6), then into this
  change unedited. `bench/summarize_phase1.py`, run again on them, gives the same summary
  byte for byte.

### What the numbers say

- With batching, the group answered every rate up to 1,000 assigns a second, but with a
  commit p50 of 0.75 s at 250 a second and an assign p99 of at least 0.98 s there, 1.55 s at
  500 and 1.80 s at 1,000. The latency limit (500 ms, provisional) rules out every rate, so the
  throughput figure is none, and the target, 500 a second under the limit, is not met.
  Phase 1 is not met.
- At 2,000 a second with batching, and at 500 a second and above without it, the runs ran
  out of free vehicles and did not count; the summary lists their latency. Without
  batching at 500 a second, the rides' completes timed out (7,946 to 8,000 times a run), so
  the vehicles were never freed.
- The two trial runs of 2026-12-24 (not measurements) had answered in 0.83 to 0.89 s at
  the median at 200 a second. So this latency was visible then, as the notes of that day
  anticipated for the rate without batching. The AI tool did not look into why before the
  runs.

### Looking for the cause (#90)

- Probably not the disk: an `fsync` after each 4 KiB write on the same ext4 virtual disk took
  0.74 ms at the median and 1.43 ms at the most, in 100 tries one after another on an idle
  machine (run by the AI tool after the measurement, in a scratch folder; not a
  measurement). No replica logged a log write and sync slower than a tick (100 ms) in any
  of the 24 runs (72 replica logs). Three replicas syncing at once beside snapshot writes
  were not measured, so syncs of tens of milliseconds under that load are not ruled out.
- A backlog that builds up and then holds: at 250 a second, each run answered fewer
  assigns than it sent over its first ten seconds or so (about 180 fewer with batching,
  about 220 without, most of it in the first five or six seconds, close to the rate times
  the median latency), and kept pace after that. So the latency rose during the warm-up
  and then held, while the group kept up: inferred from these counts (Little's law), not
  measured as a time series. What sets the level it holds at is not known.
- Snapshots stall the loop. Each replica takes one every 10,000 entries, on its loop. The
  state grows through a run, since every idempotency key and ended assignment is kept for
  a day by default, so the snapshots grow: 23 MB, 44 MB and 65 MB at the end of the 250,
  500 and 1,000 a second runs. The longest gaps between two ticks were 434 ms, 573 ms,
  784 ms, and 1.65 s at 2,000 a second. Likely, not tested, the snapshots cause some of
  them: nothing here lines them up, the 434 ms gap is longer than any snapshot the leader
  recorded at 250 a second (at most about 344 ms), and the gap at 2,000 a second is twice
  the one at 1,000 with snapshots of about the same size. Either way they come once every
  10,000 entries, so they are unlikely to make the median.
- The ~0.7 s at the median is not explained. The next step is a profile of a trial run. It
  is not a measurement and must not replace one: the numbers here stand until a fix is
  measured again from `main`.

### Decisions the AI tool made alone

- **The charts' layout.** Drawn from the real summary for the first time, the captions ran
  into the axis labels, the legend sat on a direct label, and the log-scale latency axis
  had one labelled tick. `bench/plot_phase1.py` now sizes each figure to its caption, puts
  one legend above both panels, and labels each latency panel's log axis at round values chosen from its
  own range (after the first review: 1, 2 and 5 times each power of ten had left the p99
  panel with two labels). The numbers drawn are unchanged.
- **A check of the committed results in CI**, `bench/check_phase1_results.sh`, as the
  failover results have: the summary is written again from the run files (after removing
  it, so a failing summary cannot pass as unchanged) and must match, and the list of
  attempts must cover the default evidence folder and mark the summary's commit.
- **The README, the decisions and the results** now say that Phase 1 is measured and not
  met. They had said nothing of Phase 1 was measured.
- **The runner's tests start from no committed results.** `bench/test_phase1.sh` works in
  a throwaway clone, and one of its cases assumed the repository had no Phase 1 results;
  with this change it has them, so the clone now removes them before its cases start. No
  case's assertion changed.
- **The check of the committed results, made stricter after the first review.** It now
  also fails on a summarize that crashes, on runs from a test folder or from more than one
  commit, and on any row for the summary's commit other than exactly the one the summary
  gives (marked, with the committed start time, the runs that count and the verdict). It
  cannot check the other attempts' rows, whose run files are not committed; it says so.
  After the second review it also checks the committed start time against the first
  run's start in the run files (at most 10 minutes before it), so that the start time and
  the row can't be edited together (an attempt with no run file from its first 10 minutes,
  because its runs did not finish or left no result, would fail it although right: the
  check fails safe there), and reports a crash of its own checks as a crash. Its planted fault caught a bug in the
  first try at that: the error output was redirected outside the command substitution,
  so the check never saw the traceback. After the third review it takes the attempt's
  commit from every readable run file (all must name one), not from the runs that count,
  so that an attempt in which no run counts is not refused; it checks that the start time
  is a UTC time as the runner writes it, that the Go set-up names the Go the run files
  were built with, and that exactly one row is marked as reported; and it skips an
  unreadable run file (summarize lists it) instead of crashing on it. After the final-diff
  review, the commit and Go rules leave out the runs the runner itself stopped on, which
  stay in the attempt's folder for a later call at the same commit to go on from: a run
  whose status says it was built from another commit (that status must name the commit
  its file names, and the attempt's commit, which must differ), and, for the Go rule, one
  whose status says the Go set-up changed or was refused around it. Known-good inputs of
  each kind pass. A run file with no commit, no committed Go set-up, no committed start
  time, and a start time that is not a real date each now fail with a reason, not a
  crash. An attempt with no readable run file fails with "the run files do not all name
  one commit: []": the fail-safe limit above. A run cut off after its result was copied
  and before its status was written also fails, safe, if its file names another commit
  or Go (with the commit or Go message).
- **The figures of a run from another commit or Go are labelled** (after the second
  final-diff review). Such a run can also be invalid, as the runs at 2,000 a second were,
  and summarize labelled a run's figures with its commit only when the counted runs were
  mixed, so its figures would have been listed under the attempt's commit and Go. It now
  labels them whenever the run was built from another commit than the counted runs (or
  none counted), or with another Go version than the attempt's set-up, with that version.
  After the third final-diff review, it also labels them when the run's status says the
  runner stopped on it for its Go set-up, with that status (the set-up covers more than
  the version: GOFLAGS, GOAMD64 and others), and when the run ran on another machine
  set-up than the counted runs ("mixed" is worked out from the counted runs only). The
  committed summary is unchanged by this: every run file names the one commit, Go and
  machine set-up, and no status is a Go stop.
- **The charts' lone points.** After the second and third reviews, on both latency charts,
  a series with one point (batching off, which counted only at 250 a second) is labelled
  above or under its marker, on the side away from the other series, whose line crossed
  the label when it sat to the right. The latency axes are labelled at round values, with
  a step of 1 ms to 50 s chosen to give two to six labels when too few round values fall
  in a panel's range; a panel spanning less than about 2 ms would get no label, which no
  committed chart has.
- **The measurements are published as they came out.** No run was repeated, and no rule
  was changed after the numbers were seen.

### The known-bad inputs

Planted faults, to be run three times each on the commit that merges, from a clean copy
(the pull request gives the result), all for `bench/check_phase1_results.sh` except the
last ones, which are for summarize's unit tests:
- a summary edited; a summary never committed; a file in the folder not committed;
- a summarize that stops before writing, with an exit status the check accepts; one that
  crashes with a Python traceback; one that exits with 2;
- runs from a test folder, with the summaries made to agree with them; a summary that
  names two commits, and one marked as mixed, each with summarize made to agree;
- a summarize that can't be imported by the check's own checks (a crash there);
- a list of attempts from a test folder; and its row for the summary's commit unmarked,
  with other runs that count and another verdict, with another start time, twice, or
  missing (the row given another commit);
- the committed start time edited with the row, to an hour before the first run, to
  after it, to a time that is not UTC as the runner writes it, and to one in that form
  that is not a real date; a run's start time that is not UTC;
- a run file that did not count naming another commit, or no commit; the Go set-up
  edited with the summaries, or missing; a second row marked as reported;
- a summary that names another commit than its run files, with summarize made to agree;
- a run's status saying the runner found it built from another commit when its file
  names the attempt's, when it names another attempt's commit, or when it names the
  attempt's own; a run with another Go whose status is near the runner's for a Go set-up
  that changed, but not it; no committed start time;
- summarize labelling a not-counted run from another commit only when the runs are
  mixed, not labelling one built with another Go, not labelling them when no run
  counted, not labelling one the runner stopped on for its Go set-up with the same Go
  version, not labelling one from another machine set-up when the runs are not mixed,
  and writing "built with" and nothing for a run file with no Go version (each fails its
  own test in `bench/test_summarize_phase1.py`).

Known-good inputs, which the check must pass, run the same way once, with the summaries
made again by summarize as the runner makes them: a run the runner found built from
another commit, with the same Go or another, or whose file names no commit or an empty
one, and a run with another Go whose status says the Go set-up changed during it, or was
refused after it.

The charts' layout has no test (CI has no matplotlib); the AI tool looked at each chart
after drawing it.

### Left as they are

From the first review, as not changing a number or what a reader is told:
- on the assigns-per-second chart, the hollow square of batching off at 250 a second sits
  on the hollow circle of batching on there (the two values are the same, 250);
- no case of `bench/test_phase1.sh` runs the script over committed results (recorded in
  [#92](https://github.com/suryatejb/geodispatch/issues/92) for the next measurement);
- the check does not show that the summary's commit is on `main`, which needs the whole
  history in CI; the pull request that commits the results shows it.
