## 2027-01-01: block 15, repairing what the sleeps broke

An AI tool wrote this, and I have not reviewed it. It is the working block that began at
00:02 UTC on 2027-01-01, five hours long, in the order of work I set for it, with my
answers to the four questions of block 14; the AI tool adds to this entry as work goes
on.

### My decisions for this block

- **Reviews must converge.** A should-fix item is only a correctness, safety, privacy or
  honesty problem, in code, tests, evidence or docs; everything else is a nit. A blocker
  is a should-fix item that would make merged code or published numbers wrong. When a
  pull request has used its last allowed review and its findings are answered, it gets
  one verification review: a fresh reviewer gets only the listed findings and the diff
  that answers them, and says of each "fixed" or "not fixed", with the reason. It does
  not look for new problems; anything new it notices goes into an issue, unless it is a
  blocker. It runs only when the final commit has green CI and every planted fault has
  been run on it. If every finding is fixed and there is no new blocker, the pull request
  merges.
- **Sleep detection.** Every timed run records the time at its start and end beside its
  own measured elapsed time; if they differ by more than 2 s, the laptop probably slept,
  and the run is invalid and run again. At the start of each block and after each pause,
  WSL's clock is compared with Windows'.
- **#49 and #47** each get a verification review; #47 first runs all 101 of its planted
  faults on its final commit.
- **#47's reading of the p99 limit is the one I want** (the derivation is below).
- **`internal/assign` stays as it is.** The AI tool writes the shard-map epochs under the
  full gate, with the authorship recorded as usual. I approved one outline change: the
  authorship sentence in section 12 says that an AI tool writes the core code under
  automated review, and that I review it and may rewrite core parts by hand later.
- I turned off sleep on the laptop.

### How the sleep check works

Comparing `date -u` at a run's start and end with `/usr/bin/time`'s elapsed time alone
would not catch a sleep: `/usr/bin/time` measures elapsed wall-clock time, so both grow
by the length of the sleep. #49's fault run of block 14 shows it: `time.txt` gives
2 h 12 min, the sleep included. So every timed run now goes through a wrapper that
records three clocks at its start and end: WSL's wall clock, Linux's monotonic clock
(Python's `time.monotonic()`, which does not count a suspend), and Windows' UTC clock.
Beside the run, a heartbeat writes the time every 10 s. The run is valid only if the
three elapsed times agree within 2 s and no two heartbeats are more than 30 s apart. A
planted pause of the heartbeat for 35 s made the check answer INVALID; a plain 3 s run
was VALID.

### Part 0: what the sleeps broke, and the repairs

**1. Power settings**, read without changing them (`powercfg`, and the registry for the
lid, which `powercfg` hides): the laptop uses Modern Standby (S0 low-power idle, network
connected); S1 to S3 are not available. Sleep after idle: never, on mains and battery.
Hibernate after idle: never on mains; on battery the largest value, which is never in
practice. Closing the lid: do nothing, on mains and battery. The screen turns off after
5 minutes on mains and 3 on battery.

**2. Clocks.** At the start of this block, WSL's `date -u` and Windows' UTC time agreed
within 0.2 s (the time it takes to call one from the other), so log times come from
`date -u` as before.

**3. What was running during the sleeps.** Windows' event log (Kernel-Power events 506
and 507) shows five periods of Modern Standby on 2026-12-31, each entered on an idle
timeout and left on a key press: 18:31:34 to 20:34:19, 20:35:25 to 20:36:50, 20:46:39 to
21:25:39, 21:28:13 to 23:02:27, and 23:11:09 to 23:57:33 UTC. Work went on for a few
minutes after each entry, so the work stopped from about 18:36 to 20:34, 20:51 to 21:25,
and 21:32 to 23:02. The third period had not been noticed; it accounts for a 35-minute gap
in the session log.

| Run | When | Verdict |
|---|---|---|
| #49's planted faults on 65c74e6 (`proofs-stall8`) | started 18:36; its faults ran 20:36:56 to 20:48:23 | **Invalid**: its process started before the first standby, and its last faults ran across the standby entry at 20:46:39. Run again. |
| #47's planted faults on a2b51e3 (`proofs-p1n`) | 20:45 to 23:03, stopped | **Invalid** and incomplete: gaps of 2,072 s and 5,399 s between its files; 57 of 101 never ran. Run again. |
| #5's planted faults, re-run (`proofs-rerun-pr5`) | 20:46:12 to 20:47:20, no gap over 45 s | **Invalid** under the rule: it straddled the standby entry at 20:46:39. Run again. |
| The final-diff reviews of #49 and #47 | across the first standby | **Valid**: a review reads a diff; it is not timed. |
| #47's local unit tests on a2b51e3 | before 20:45 | Valid, not timed; the fault run's baselines run them again. |
| CI waits | across several standbys | Each result checked again with `gh` (step 7). |
| Files written | | The session log's times were read from the clock as each line was written; three lines that gave the sleep times wrongly are corrected. |

**4. Evidence folders of block 14.** Only `proofs-p1n` was incomplete: its `time.txt` is
empty, as the run was stopped before `/usr/bin/time` wrote it. Each invalid folder is
marked so in its README.

**5. Left behind.** Nothing: no `assignd`, `assignload` or test process running, no test
cluster's port in use, and no log lock file or boot-ID marker (the markers live on a tmpfs
inside WSL, which was emptied when WSL restarted).

**6. Git.** Every worktree clean and no merge, rebase or commit half done. Three things
were off, and fixed:
- three old working copies in the AI tool's temporary folder had lost their files in the
  cleanup; only tracked files were missing, and their branches are kept. They were
  removed. One of those branches holds a commit that was never pushed, and it is kept;
- a `REBASE_HEAD` file left from 2026-12-20, with no rebase in progress, was removed;
- the local copy of #29's branch held a merge of an older `main` that was never pushed;
  it was reset to the pushed branch, as #29 gets a fresh merge of `main` after #21.

**7. CI**, checked again with `gh`: green on `main` (b25f2b1), #49 (65c74e6) and #47
(a2b51e3); red on the old heads of #21 and #29, as recorded before (#42's stalls).

**8. Moved files.** The end-to-end drafts, the tools and the drafts folder are intact.
The leak scanner's list of allowed exceptions is not there; the scanner then allows no
exception, its strictest mode, and a planted email was still refused.

**9. The session log.** Three lines gave the sleep times as "18:41 to 20:34" and "about
21:35 to 23:00"; each now carries the times from the event log.

### The re-runs

- #5's planted faults, under the sleep check (`2027-01-01/proofs-rerun-pr5b-20270101T0010Z`):
  29 of 29 caught on d009606 (#5's final commit), on 3f5d5b6 (the commit of its gate
  run) and on `main` (b25f2b1). The sleep check: VALID, the three clocks each giving
  42.1 s.

### Why the p99.9 bounds the p99 (answer 2)

A counted run measures the latency of m assigns; c more were censored (never sent, or
sent with no answer), so their latency is unknown. The true p99 is the value at rank
round(0.99 (m + c)) of all m + c latencies, sorted. The worst case for it is that every
censored latency is larger than every measured one; any other placement can only move
the value at that rank down. In that worst case, the true p99 is the measured latency at
rank round(0.99 (m + c)).

If c is at most 0.9% of m, then 0.99 (m + c) is at most 0.99 × 1.009 m = 0.99891 m, which
is less than 0.999 m. Rounding keeps that order, so the true p99's rank is at most the
measured p99.9's rank, round(0.999 m). So the true p99 cannot exceed the measured
p99.9. The histogram reports each quantile as the highest value of its bucket, which is
at least the value at that rank, so the bound still holds for the recorded p99.9. Clamping values at the histogram's top (60 s)
keeps their order, so only a reading at the top is a lower bound and gives no upper
bound.

So a run whose p99 is exact counts as under the 500 ms limit if that p99 is under it. A
run with censored assigns counts only if they are at most 0.9% of those measured and
its p99.9 is under 500 ms. Otherwise its p99 is not shown to be under the limit.
