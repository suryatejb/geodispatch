## 2026-12-31: block 14, the last reviews of #49 and #47, and the fault re-runs

An AI tool wrote this, and I have not reviewed it. It is the working block that began at
18:30 UTC on 2026-12-31, five hours long, in the order of work I set for it, with my
answers to the seven questions of block 13; the AI tool added to this entry as work
went on.

### My decisions for this block

- **Final-diff reviews.** This replaces the limit of two final-diff reviews and the one
  extra review of block 11. After a pull request's four full review rounds, any change
  gets a final-diff review of only the changes since the last reviewed commit, whether
  the last finding was a blocker or a should-fix item. One runs only when the final
  commit has green CI and every planted fault has been run on it. A pull request gets at
  most three. If the third is not clean, the pull request stays open with its findings
  listed.
- **No early stop.** When an item is blocked, the reason goes in the log and the next
  item that can proceed is taken, including fallback documentation work. The block ends
  early only if nothing at all can proceed.
- **Snapshot installs.** The gaps at a snapshot install stay out of the test timing. An
  issue records that a replica must keep ticking and answering messages while it
  installs a snapshot: #52.
- **Old local evidence folders** stay as they are.
- **A CI runner is not a guide for production.** The stalls measured on CI set only the
  test clusters' timing. Production's election timing is to be set from stalls measured
  on AWS in Phase 8: #53. Nothing changes for production now.
- **#49 and #47** each get one more final-diff review. For #49 that was its fourth final-
  diff review, for #47 its third; for both it was the last.
- **The assign p99 limit** stays at 500 ms, provisional, and a p99 that is only a lower
  bound does not count as under it.
- **The Python fault re-runs.** Every merged pull request's Python planted faults are
  run again with the fixed runner (no stale bytecode). The AI tool ran each file twice:
  on that pull request's own final commit and on current main. A fault not caught would
  get an issue and a fix.

### Merged

Each after automated checks under the docs-only gate, without my review.

- #55, the fallback work I set for when the list is blocked: the outline's section 12
  documents, from saved evidence only.
  - A new `docs/fault-report.md` for Phase 1 on `main`: the faults injected, the
    Porcupine and TLC checks, seven bugs found and how each is reproduced, and what none
    of it proves (no failover under load yet; local only).
  - The README's status, stack, architecture and limitations, and `docs/decisions.md`'s
    D1, D2 and D4, now say what Phase 1 has built and checked, and that nothing of it is
    measured yet.
  - "Who did what" in the lessons brought up to date; their contents list already
    matched the headings.
  - The Phase 0 section of `docs/results.md` is unchanged: the AI tool checked its
    numbers against the saved `bench/results/phase0/summary.json`, and all match.

### Open

- **#49, the stalls on CI: open, not mergeable under the gate.** Its last final-diff
  review (c1f8aa0..72cd752) found no blocker, two should-fix items and two nits:
  - The notes said three slowed syncs in a row, about 2.7 s, would not end the
    leadership. etcd raft's CheckQuorum counts fixed windows of `ElectionTicks` leader
    ticks, not a sliding one. A silence under 2 s can't end the leadership, one of 2 to
    4 s ends it only if it covers a whole window, and one of 4 s or more always does.
    So three slowed syncs can end it.
  - A sentence ("so three in a row ... possible") did not follow from the one before it.
  - The CI run of c1f8aa0 was not named with its commit and its saved log, and a test
    comment's wording was loose.

  The AI tool answered all four in 65c74e6 (the notes, the list of saved logs and one
  test comment; no code change). CI is green on it (run 53018183354), and every planted
  fault is caught on it (32 of 32, each in 3 of 3 runs). No review may read it. I decide:
  merge it on my own review, or allow another review. #21 and #29 wait for it.
- **#47, the Phase 1 measurement scripts: open, not mergeable under the gate.** Its last
  final-diff review (02ac6f6..f7fd421) found no blocker, two should-fix items and five
  nits:
  - The rule that a run with censored assigns has only a lower-bound p99 was too strict,
    and its reason was wrong. A counted run leaves at most 1% of its assigns unsent; if
    the censored ones are at most 0.9% of those measured, the measured p99.9 is above the
    true p99, so it bounds it. And clamping values at the histogram's 60 s top keeps
    their order, so only a reading at the top is a lower bound.
  - Captions and the text about the hollow points in the plots were not updated.
  - Five nits: the notes' bullet on my decision, the header and `summary.json` in the
    case of runs that are partly counted, a planted fault that duplicated another, and
    the target line giving no reason.

  The AI tool answered both should-fix items and three nits in a2b51e3: a run's p99 now
  counts as under the limit if it is exact and under it, or if its upper bound (the
  p99.9, when the censored assigns are at most 0.9% of those measured) is under it. This
  keeps my stricter reading: a p99 that is only a lower bound, with no upper bound under
  500 ms, does not count as under the limit. Two nits are left for the Phase 1 cleanup
  (`summary.json`'s counted runs in the mixed case; the target line's reason). CI is
  green on a2b51e3 (run 53035657895). Its planted faults
  have not all been run on a2b51e3: the run was stopped at the block's end, with 44 of
  101 run, each caught in 3 of 3 runs, and the other 57 never run. They must all be run
  again before the gate's planted-fault item is met. I decide whether #47 merges on my
  own review or gets another review.

### The Python fault re-runs (answer 7)

Before block 13's fix, the planted-fault runner let Python reuse stale bytecode, which
could hide a fault or, in rare cases, count one as caught that was not. Of the merged
pull requests:

- #5 (the Phase 0 summary rules, `bench/summarize.py`) is the only one with faults
  planted in Python code. Its own fault script already deleted `bench/__pycache__` and
  ran Python with `-B` and `PYTHONDONTWRITEBYTECODE=1`, so it was never exposed to the
  problem. The AI tool ran it again in WSL from fresh clones:
  - on d009606, #5's final commit: 29 of 29 faults caught;
  - on 3f5d5b6, the commit of the original gate run (same `bench/`): 29 of 29;
  - on main (b00055a): 29 of 29. `bench/summarize.py`, its test and `runcheck.py` are
    unchanged on main since #5 merged.
- #1 (`tools/check_links.py`) has no planted faults in Python code; #36's faults plant
  into Markdown. #25 was closed, not merged.
- Go planted faults were never exposed: Go caches builds by the content of the sources,
  not their modification time.

No fault went uncaught, so no issue or fix was needed.

### Issues opened

- #52: a replica must keep ticking and answering messages while it installs a snapshot.
- #53: Phase 8 sets production's election timing from stalls measured on AWS.

### Not started, and why

- #21 and #29 wait for #49.
- The end-to-end test needs `tools/assigntest.sh` from #47, and no pull request may
  stack on another, so it waits for #47.
- The Phase 1 measurements, visuals and results wait for #21, #29 and #47; the Phase 1
  nits cleanup and Phase 2 come after them.

### Deviations

Each is in the session log, with what the AI tool did about it.

- The AI tool's temporary folder was partly emptied by a cleanup during the week: the
  working copies of four branches had every file deleted. Each copy's last commit
  matched its pushed branch and nothing uncommitted was lost; the copies were
  recreated, and working files now live in a folder that is not cleaned.
- About 2 hours passed (18:41 to 20:34 UTC) with no work, most likely because the laptop
  slept, and again about an hour and a half (from about 21:35 to 23:00 UTC), so the
  block's wrap-up began at 23:02, after its set time of 23:00, and #47's fault run could
  not finish. The deadline did not change. #49's planted-fault run on 65c74e6 started before
  the sleep and did its work after it, so its wall time (2 h 12 min) is not a measure of
  the run.
- Two mistakes in a2b51e3's first draft failed locally and were fixed before the commit:
  a new test expected a median row of 999.9 instead of 1000.0, and the new code read a
  key that runs that are not counted do not have.
- Two planted faults for a2b51e3 had expected messages that did not match the test's
  real output (unittest shortens long strings); they were fixed from the real output
  before the fault run. One fault, on an exact p99 being dropped, had no test that
  caught it; a test assertion was added for it.
