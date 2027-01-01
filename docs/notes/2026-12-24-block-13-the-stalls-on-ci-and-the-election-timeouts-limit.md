## 2026-12-24: block 13, the stalls on CI and the election timeout's limit

An AI tool wrote this, and I have not reviewed it. It is the working block that began at
13:57 UTC on 2026-12-24, in the order of work I set for it, with my answers to the twelve
questions of block 12; the AI tool added to this entry as work merged.

### My decisions for this block

- `ElectionTicks` has an upper limit of 100, refused with an error that says why.
- #42 is fixed before #21 merges: CI records the gaps between ticks and between
  messages, the test clusters' timing is set so that the worst stall seen can't end a
  leadership, production stays at 10 ticks, and a planted fault shows that the old
  timing fails under a 260 ms stall.
- `TestMessagesFollowTheLog` forces several elections and counts them.
- Nits wait for one cleanup pull request at the end of Phase 1, which takes only those
  that touch correctness, privacy or a reader's understanding. #41's 10 s bound stays.
- CI run IDs stay in the notes.
- A short end-to-end test in CI runs `assignload` against a real `assignd`.
- Phase 2's option A is approved, with the `internal/assign` changes it needs, and the
  TLA+ model is to cover the abort, the deadline and the keys kept.
- #47 keeps 4,096 in flight and 8,000 vehicles, and adds a latency limit, which the
  notes propose as provisional, with the whole latency-versus-rate curve.
- The README of #40's first review, which names a findings file that is not there, stays
  as it is: the mismatch is recorded here. `README-review-40-r1.md`, in the evidence
  folder of 2026-12-24, lists a second file, `review-40-r1-findings-20261224T0620Z.txt`,
  as the review's report; no such file is there (the tool's own safety check refused to
  write it). The first file it lists, of 9 bytes, is marked outdated. The review's
  findings are in #40's description.

### Merged

Each after automated checks, without my review.

- #50, an upper limit of 100 on `ElectionTicks`
  (`docs/notes/2026-12-24-an-upper-limit-on-the-election-timeout.md`):
  - `Config` refuses more, with an error that names the limit and why it exists: a
    failover waits for a follower's election timeout, about ElectionTicks to twice as
    many ticks.
  - The limit stops gross misconfiguration. It does not by itself keep the 2 s failover
    target, because the tick has no limit.
  - The gate:
    - 6 of 6 planted faults caught on the final commit;
    - one full review and one final-diff review, neither with a blocker or should-fix
      item (nits left for the cleanup pull request);
    - CI green.

### Open

- #49, the stalls on CI (answers 3 and 9): open, not mergeable under the gate. Its
  extra review (the one rule 4 allows) found one should-fix item: the notes' reasoning
  about a follower's 1.8 s tick gap was wrong (1.8 s is under the 2 s window, and a
  follower's own tick gap does not bring its election closer). The AI tool rewrote that
  reasoning in 72cd752; CI is green on it and every planted fault is caught on it (32 of
  32), but no review is allowed on it. I decide: merge it on my own review, or allow one
  more review. #21 and #29 wait for it.
- #47, the Phase 1 measurement scripts with the latency limit (answer 11): open, not
  mergeable under the gate. Its four full reviews and two final-diff reviews are used.
  The last final-diff review found one blocker:
  - two planted faults had the same name, so one of them was never planted, and the
    count "85 of 85" was wrong (84 were planted and caught);
  - three should-fix items:
    - a counted run can leave up to 1% of its schedule unsent, so its p99 can be a lower
      bound that the latency limit treated as exact;
    - the reason "more than one commit" had no test;
    - with runs from two commits or machine set-ups, the counted runs were listed
      beside each other.

  Rule 4's extra review applies only when there is no blocker, so none was run. The AI
  tool answered every finding anyway in f7fd421 (CI green, run 51630073097;
  98 of 98 planted faults caught on it). A p99 that is only a lower bound is
  now not shown to be under the limit: that is the stricter reading, and its choice, for
  me to keep or change. I decide whether #47 merges on my own review or gets one more
  review.

### Not started, and why

- The end-to-end test (answer 7) needs `tools/assigntest.sh` from #47, and no pull
  request may stack on another, so it waits for #47. The AI tool wrote and tried it
  outside the repository: a real local run passed in 22 s and left nothing running, and
  in a local trial the planted fault on the server's Assign times made it fail.
- #21 and #29 wait for #49; the Phase 1 measurements, visuals and results wait for #21,
  #29 and #47; the Phase 1 nits cleanup and Phase 2 come after them.

### Deviations

Each is in the session log, with what the AI tool did about it.

- Two log times were written before the clock was read (14:57 for 14:07; 14:20 for
  14:18); both corrected.
- The first planted-fault file for #49 deleted a call, which left a variable unused, so
  one fault did not build (15 of 16 caught); it was fixed and run again alone on the
  same commit (1 of 1).
- #49 first set `worstStall` to 680 ms, taken from #21's notes ("200 to 680 ms ...
  through most of the run") without reading #21's saved CI logs line by line. Its first
  review asked for evidence about the snapshot gaps. Reading those logs then showed:
  - longer gaps: 980 ms, 1.28 s and 2.36 s, each as a follower installed a snapshot;
  - one gap of 700 ms that is not at an install.

  `worstStall` became 700 ms. The final-diff review then found that some of those gaps
  are only "the longest" of a stretch of the log, not placed in time. Counting every
  gap not shown to be at an install made `worstStall` 900 ms, and the test clusters'
  ticks 40 ms and 250 ms.
- #49's first review brief said the local race run passed 276 tests. The later run,
  counted from `go test -json`, passed 125 tests and subtests. The method behind 276
  could not be reconstructed, so it is not used.
- #49's fault runner held a local path with the Windows user name. The copies of it in
  earlier local evidence folders still do; they were never published. The runner now
  takes the path from an environment variable.
- The planted-fault file for #49's commit d9bfd29 had three expected messages out of
  date (the test's message had gained a second sender). Those three failed with their
  planted map in every run but were not counted; they were run again on the same commit
  with the message corrected (3 of 3).
- #49's review count: the session log called its second final-diff review "rule 4's
  extra". The gate allows two final-diff reviews, so that was the second normal one, and
  the one extra review rule 4 allows came after it.
- #47's fault file for its commit d84652a moved two faults' anchors with the code they
  plant into; their expected messages did not change.
- #47's planted fault "censored-ignored" on d84652a failed with its planted change in
  every run, but its expected message was out of date, so it was not counted; it was run
  again alone on the same commit with the message corrected (1 of 1).
- The same happened with #47's fault "not-counted-rate-unlisted" on 02ac6f6: it failed
  its test in every run, but its expected message was out of date after the "≥" lower
  bounds were added; it was run again alone on the same commit with the message
  corrected (1 of 1).
- The planted-fault runner let Python reuse stale bytecode. On f7fd421, one of #47's
  faults (kept-unmarked) showed as not caught: its test passed with the fault planted.
  Planted by hand, it fails that test as expected. The planted line has exactly the
  length of the line it replaces, the runner plants and restores files within a second,
  and Python trusts a cached `.pyc` whose source has the same size and modification
  second, so the test ran the unplanted code. The runner now writes no bytecode, and
  all 98 faults were run again with it on the same commit. Earlier runs of Python faults
  used the same runner. There, a stale cache could hide a fault, so that it showed as
  not caught; in this block, every other fault shown as not caught failed its test, and
  only its expected message was out of date. It could also count a fault
  as caught that was not, but only if a stale planted file of another fault failed with
  this fault's expected message. That was not checked for the earlier runs
  (anticipated, not yet encountered).
- A usage limit paused the work some time after 15:59 UTC (the last log line before it)
  until 16:10 UTC; work went on within the same deadline.
