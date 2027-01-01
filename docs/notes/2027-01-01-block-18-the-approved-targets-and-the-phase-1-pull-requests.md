## 2027-01-01: block 18, the approved targets and the Phase 1 pull requests

An AI tool wrote this, and I have not reviewed it. It covers one working block, which
began at 10:18 UTC on 2027-01-01 on my "continue", with a 10-hour deadline (20:18 UTC) and
a wrap-up from 19:48 UTC. The AI tool adds to this entry as the work goes on.

### My decisions for block 18

- **The revised targets are approved.** The targets that Phase 0 proposed are now in
  the outline's section 2 (#70). That meets Phase 0's last "done when" item.
- **No wasted re-runs (rule change 5).** The standard stays the same.
  1. A pull request takes `main` in only if there is a conflict, or if `main` changed
     files that it touches or that its tests and faults depend on. Otherwise it merges as
     it is, and `main`'s CI must pass on the merge commit.
  2. Planted faults run once per pull request, on the commit that will be merged, after
     the last review's findings are answered. Reviews need only green CI. The
     verification review runs on that same commit.
  3. Up to three fault runs may run at once, each on its own CPUs, if WSL has at least
     3 GB free before each one starts. None may run during a measurement.
  4. No pull request goes past its review limits.
- **The order of work:**
  1. #67;
  2. #21;
  3. #29;
  4. the Phase 1 measurements, with a judgement of #52 against the 2-second failover
     target;
  5. the Phase 1 visuals, results and fault report;
  6. the check of each Phase 1 "done when" item;
  7. Phase 2 with option A, if Phase 1 is met.

### A review past the limit

#21 had a fourth final-diff review in block 17 (fd-fail4, on ed2590a..6726146). The gate
allows three per pull request, so this was one more than allowed. The AI tool read my
block 16 list ("its final-diff review") as an order to run one more. The limit holds:
#21 gets no further final-diff review. What remains for it is the verification review of
the fourth review's answers, as rule change 3 sets out.

### #70, the approved targets

- The outline's section 2 now has the revised rows. The index tier keeps up with
  100,000 updates/s. Nearest-k has a p99 under 10 ms and a p99.9 under 25 ms at
  2,000 queries/s, end to end through the gateway. The other rows are unchanged.
- The results and the README keep Phase 0's own targets beside its numbers, because those
  are the targets it was measured against.

### #67, the end-to-end script's watchdog

- The runs on #67's final commit, 398b499, ran at the same time on separate CPUs, as rule
  change 5 allows. Each had a valid sleep check.
  - The planted faults (`e2e_faults9.py`, 34 faults) ran on CPUs 0-7. All 12 unplanted
    baselines passed, and 34 of 34 faults were caught, each in 3 of 3 runs (3071 s).
  - The 400-run sweep ran on CPUs 12-15: 400 of 400 runs stopped their run when signalled
    20 to 79 ms after the start, and none hung (471 s). Before the fix, on `main`, a sweep
    of the same kind hung 5 of 400.
- These are the runs that #67's notes say "are to run after this note is committed". They
  are recorded here rather than in #67's notes, so that the commit they ran on is the one
  that merges.
- The verification review was given round 4's findings, the diff that answers them and
  the facts above. It found all 8 items fixed and no new blocker. It could not see the
  saved output of the sweep on 94258b2, which #67's notes cite. That output is saved
  (400 of 400 stopped, with a valid sleep check). Its two new nits, the script's header
  and two unwrapped lines of the notes, are in #72.
- #67 merged as 1ecd2c8. `main`'s newer commits touched none of its files, so `main` was
  not merged into the branch first (rule change 5).

### #21, the failure test

- `main` was merged into #21 (b1f84d3) for #67's fix: CI's e2e job runs the script that
  #67 fixed. There were no conflicts.
- Both of #21's fault sets run on b1f84d3, the commit that will merge, at the same time
  on separate CPUs: `fail_faults12.py` (49 faults) on CPUs 4-11 and
  `faildiag_faults4.py` (35) on CPUs 12-15.
- CI is green on b1f84d3. On 04fb4b4 it had been red only from the flake that #67 fixed.
- Both fault sets caught every fault, each in 3 of 3 runs, with both sleep checks valid:
  49 of 49 in 1 h 49 min, and 35 of 35 in 17 min. The failure-test faults took about
  7.4 min each, against about 5.6 min in block 17, which fits 04fb4b4's longer wait after
  the kill.
- The verification review found the four should-fix items and four of the nits fixed.
  It found nit 5 not fixed: two answered paragraphs were still not rewrapped. It also
  noticed that the notes gave the cause of one red CI run as fact when it was inferred,
  and that two fixed problems were still listed under "Not fixed".
- So #21 did not merge on that review. The AI tool answered all three in a commit that
  changes only notes (3f3a263). It did not run the faults again, because rule change 5
  asks for that when the code changes. A second verification review checked only those
  three items and found them fixed. Its one cosmetic nit is issue #74.
- #21 merged as ee014c9, after automated review, without my review.

### #73, a lesson learned

While #21's faults ran, the AI tool added #67's story to the lessons learned ("A signal
to the whole group stopped the watchdog too"), from #67's notes and its saved sweeps,
under the docs-only gate. It merged as 5f28df9.

### Work readied while #21's faults ran

None of this is pushed: each piece waits on #21, and pushing it now would stack a pull
request on another, which the gate forbids. So the rule to push work in progress every
30 minutes can't apply to it until #21 is on `main`. Once #21 merged, #29 took in `main`
and was pushed, and the failover change became #75, from `main`.

- **#29, proposal batching.** The AI tool merged #21's final commit into it (40406db, no
  conflicts). It also readied the folder for its fourth and last full review. The third
  review's report had been kept only in a temporary folder that was later cleared; the AI
  tool copied it word for word from its own saved record of that session. The review runs
  once #29 is pushed and its CI is green, as rule change 5 asks.
- **#66, the failover at production's timing.** The AI tool drafted the change: the
  failure test at `assignd`'s own 100 ms tick when `GEODISPATCH_FAILURE_TICK=production`
  is set, a runner, a summary that applies rules written before any run, and the two
  Phase 1 charts. Decisions it made alone:
  - The chart tests are a script run by hand, because CI's bench job has no matplotlib,
    and a test that skipped there would pass without checking anything.
  - Reading its own draft, it found that no test checked what the saved report records
    (the tick and the catch-up), and that two of the charts' refusals had no test. It
    added the tests.
  - It ran the changed test once at the production tick to see that the mode works, after
    the rules were written. The notes say so, and that run is not a result.
  - Its planted faults: 33 for the setting, the report, the summary's rules and the
    runner, and 5 for the charts, run with Windows' Python, which has matplotlib.
- **Parked: GeoPulse's docs-capture tool**, for the terminal output beside the Phase 1
  charts. Its self-test uses made-up values (an account number, addresses, a Windows
  path) that the leak scan refuses. Allowing them, or splitting the strings so that the
  scan misses them, would loosen a check, so I decide. Until then, a visual's terminal
  half can be real log lines in a code block.
