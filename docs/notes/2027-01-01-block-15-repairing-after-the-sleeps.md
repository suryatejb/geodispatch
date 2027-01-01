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
- #49's planted faults on its final commit, 65c74e6, under the sleep check
  (`2027-01-01/proofs-stall9-20270101T0011Z`), replacing block 14's run that spanned a
  sleep: 32 of 32 caught. VALID: 704.1, 704.1 and 704.2 s on the three clocks, and
  the longest gap between heartbeats 11 s, over 73 of them.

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

### The merges

- **#56**, the outline's authorship sentence, under the docs-only gate: CI green, the
  link check and the leak scan clean.
- **#49**, the stall fix, after its verification review on 65c74e6: each of the four
  findings of its last final-diff review was fixed, and no new blocker was found. The
  three things the reviewer noticed besides went into issue #58; the third, whether
  CI's slowest syncs were as the notes say, was checked against the CI log (148, 906,
  929 and 902 ms), and a comment on #58 says so. main's CI on the merge commit,
  a6d9ca8, was green.

  **A correction to #49's merge commit.** Its message says #49 was merged after four
  full rounds of review. In fact #49 had one full review, four final-diff reviews and
  one verification review. The message was already on `main`, and history is not
  rewritten, so the correction is here.
- **#47**, the Phase 1 measurement scripts, after its verification review (rule change 3).
  All 109 planted faults were run on its final commit, a5c69f3, under the sleep check:
  108 were caught in a first run; the other made its test fail with another message than
  its fault file expected, because a5c69f3 had added an earlier check to the same test, so
  its expected message was corrected and it was run again alone (caught in 3 of 3). The
  verification review found six of the seven findings fixed and one, N4 (two planted faults
  with the same plant), "not fixed" only because its brief lacked the planted-fault file,
  which is kept outside the repository. That omission was the AI tool's; it gave the same
  reviewer that file for N4 alone, and the reviewer found N4 fixed. I count this as one
  verification review with its input completed, not a second review; it is a deviation
  from the rule as written, and I list it as one. Two things it noticed besides went into
  issue #60. `main`'s CI on the merge commit, 42acc04, was green.

### A flaky test on `main`, found while merging it into #21

Running #21's tests under the race detector after merging `main` in showed two failures.
One was the merge's: `main` had moved `internal/raftnode`'s test tick from 10 to 40 ms, and
#21's `TestSlowSyncsAndLateTicksAreLogged` still matched "(the tick is 10ms)"; its patterns
now follow the constant. The other was `main`'s own: `TestContendedHistoryIsLinearizable`
failed 1 of 8 runs on `main` with "the run did not fail over". The AI tool held #21, and
fixed it in its own pull request from `main`, #59; the causes are in
[its notes](2027-01-01-the-linearizability-run-waits-out-each-election.md). Its first
review found that the first account showed when the elections came but not why no try met
them; logging every try then showed the second cause, clients herding onto one replica.
Its first final-diff review then found that picking a replica at random makes a miss less
likely but not impossible, which the notes had not said, and that the account did not keep
the causes apart run by run. The notes now have a table of all six failing runs and say
that a run seeing a change still depends on chance, bounded only by runs. 48 runs of the
next commit all passed, but one had a single try that saw a change, so the AI tool added
a random pause after a failed try; 48 runs of that passed with at least four in each. The
second final-diff review found the table still stated inferences as findings; the column
is now labelled as an inference.
The third, the last the gate allows, found four more should-fix items, all in the notes'
wording: one run's entry offered the random pause as a likely fix against its own row,
another left out a replica's restart, one sentence contradicted how the runs were made,
and one credited me with an inference I had not made. After the answers, CI and all 28
planted faults on the final commit, a verification review found all nine of its findings
fixed and no blocker, and #59 was merged after automated review, without my review. What
it noticed besides (a time rounded down, uneven line wraps) is issue #62. `main` had gained
#47 since #59's branch started; the two touch no common file, and `main`'s CI ran on the
merge commit, and it was green. #21 then took `main` in again.

### The end-to-end test

The end-to-end test I asked for in block 13 (answer 7) went into #61, from `main` after
#47, with the files drafted then.
Its first CI run failed only shellcheck (`cd` without `|| exit`), and the second only
shellcheck again (SC2016, an info-level note on a single-quoted command meant for an inner
shell); the second fix was checked first with CI's shellcheck version, installed locally,
and CI then passed. Its first full review found three should-fix items (the notes stated
fault results before the runs; no case had a valid verdict with a failing check; the
timeout did not reach the run's process groups), and its first final-diff review three
more (the new stop used SIGKILL only, so tools/assigntest.sh's own cleanup never ran; the
signal path had no case; no fault targeted the leftover check alone). Answering the last
found a flaky case in the script's own test, whose cause and fix are in
[its notes](2027-01-01-an-end-to-end-test-of-assignments.md).

Its second final-diff review found four more should-fix items, answered in one commit. A
trial run of that commit then failed its own timed-out case: the watchdog read its process
ID inside a command substitution, which has an ID of its own, so the guard always stopped
it. After that fix a passing run still logged the shell's "Terminated" notice; that fix
came with a check in the script's test. The third and last allowed final-diff review found
two should-fix items, both windows at the run's start (a signal before the run's process
ID or session was written down could leave the run going), and seven nits. After the
answers, with CI green and all 29 planted faults caught on the final commit, a
verification review found both fixed and no blocker. #61 was merged after automated
review, without my review; what is left is issue #65. `main`'s CI on the merge commit,
2aa909d, was green.

### The Phase 1 nits

The small things the verification reviews sent to issues #58, #60 and #62 went into #63,
from `main`: the Phase 1 summary's stop reason now names the cause a run shows (it had
named a cause that did not happen when a censored run's p99.9 was over the limit), a test
comment and a note label a prediction as one, and one time in the linearizability notes is
given to three decimals; the causes are in
[its notes](2027-01-01-the-phase-1-nits.md). Its full review and its final-diff review
found no blocker and no should-fix item. The nits of the last one are issue #64; one of
them corrected a reason the AI tool gave for leaving a nit: the summary does keep the
number that would tell two causes apart. #63 was merged after automated review, without my
review. Issue #52 is a feature, not a nit, and gets its own pull request; #53 is Phase 8's.

### A mistake in a fault run

The AI tool ran #21's diagnostics faults with the wrong runner: their file is written for
`faults5.sh`, and it ran them with `faults3.sh`, which read every expected message with a
"- " in front. Every fault came out "not caught", although each planted test had failed
with the right message. The run is marked invalid in its folder, and it was run again
with the right runner.

### Issues opened and closed

- Opened and closed in this block: #58 (what #49's verification review noticed), #60 (a
  case the Phase 1 summary's stop reason left out) and #62 (one rounded time and three
  long lines in the linearizability notes); all three were fixed in #63.
- Opened and still open: #64 (a sharper stop reason for the Phase 1 summary, and two
  planted faults to add) and #65 (what the end-to-end test's last reviews left).
- Still open from block 14: #52 (a replica must keep ticking while it installs a
  snapshot) and #53 (Phase 8's election timing).

### Where the block stopped

- **#21**, the failure test, has `main` up to #59 merged in and green CI on its last
  commit. Its diagnostics faults were all caught on that commit (35 of 35); its other
  48 planted faults were still running at the wrap-up, each of the first 16 caught in 3
  of 3 runs, and their folder gets its README when they finish. Its final-diff review
  waits for that run. It also still needs `main`'s newer merges (#63 and #61); their
  files and its files do not overlap.
- **#29** waits for #21.
- **The Phase 1 measurements** wait for #29: `bench/phase1.sh` starts `assignd` with
  `-batch`, which only #29 adds, and the runs need an otherwise idle machine for about 45
  minutes. The visuals and the results page come after them.
- So Phase 1 is not done: its write-ahead log, snapshots and conditional assign are
  built and on `main`, but its failure test, measurements, visuals and results are not.
  Phase 2 has not started.

### Deviations

Each is in the session log, with what the AI tool did about it.

- #59 and #63 were merged without `main`'s newer commits merged into their branches
  first; in each case the files did not overlap, and `main`'s CI on the merge commit was
  green. #61 was merged the same way, with its files checked against `main`'s newer ones,
  and `main`'s CI on its merge commit was green too.
- #49's merge commit miscounts its reviews; the correction is above.
- #47's verification review had its brief completed with one missing file (above).
- One fault run used the wrong runner and was run again (above).
- One time in the session log was first written without reading the clock, and was
  corrected.
