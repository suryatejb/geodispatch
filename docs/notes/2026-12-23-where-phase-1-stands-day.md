## 2026-12-23: where Phase 1 stands, day

An AI tool did this day's work while I was away, and I have not reviewed it. The session
was planned for ten hours; it stopped after about five, at about 10:40 UTC, at the
tool's usage limit. The AI tool wrote this entry afterwards, in the next session.

Merged into main since "where Phase 1 stands, night", each after automated review
without my review: the night's notes (#24); a retry after the heal in the rejoin test
(#27); a fix to the replica, found by the failure test, so that a write waiting on a
replica that installs a snapshot is answered (#28); and the Porcupine check (#22). A
throwaway pull request (#26) showed that the commit-email check refuses a commit with
another address; it was closed unmerged, as planned.

Open, not merged, when the session stopped:

- **#25 (using less of GitHub Actions) and #30 (the replica's commit and snapshot
  metrics).** The fourth review round of each, the last my rule allows, found one
  should-fix item. Each was answered (#25 in a2dafc3, #30 in c8a594b), but no review had
  seen those answers.
- **#31 (replica test ports below the ephemeral range).** Its fourth round found no
  blocker or should-fix item; a lint fix for CI came after it, and no review had seen
  that fix.
- **#32, the assignment load generator.** Its first review found seven should-fix items;
  all were answered, and the second review had not finished when the session stopped. On
  commit 9a81869, 22 of its 25 planted faults were counted as caught. For each of the
  other 3, the test failed in all 3 of its runs, but with a message other than the one
  the fault expected, and those expected messages were the ones in error. Until they are
  corrected and the faults run again, the 3 don't count as caught.
- **#21, the failure test** (draft). In the run saved from commit 0b4c9f5, writes were
  unavailable for 347 ms after the leader was killed, and the new leader was elected
  after 324 ms. For each client, the test takes the time from the kill to the end of its
  first write that was started after the kill and answered with a result. Unavailable
  (347 ms) is the longest of these, the time until every client could write again. The
  shortest, the first answered write, was 342 ms. The election is the time from the kill
  to the new leader's first leadership line: the kill and the writes are timed by the
  test, and the line carries the time the replica wrote it, so the election time comes
  from two processes reading one machine's clock; the write times come from the test
  alone. The test's checks, including that no acknowledged assignment was lost, found no
  problem, and the lagging replica caught up from one snapshot. That is one run of three
  replica processes on one laptop, not a distribution, and nothing of it ran on AWS. On
  the CI runner the test fails: in one run there, by the test's own report in its CI
  log, 2,000 writes took 42.5 s, and a write's tries ended with "proposal dropped (no
  leader?)". That one run does not show why those writes took so long or why proposals
  were dropped. CI stayed red after two fix attempts, so it is not merged. I count that
  as a liveness problem to find before the test is sized to the machine.
- **#23, the TLA+ model** (draft), now with the settling step. I allowed it two review
  rounds beyond the usual four. The sixth and last found one should-fix item, still
  open: the notes' claim that "StaleClients changes nothing in the settling
  configurations" is not supported by a TLC run.
- **#29, batching with a switch to turn it off** (draft). My condition for merging it is
  that the failure test passes in both modes, which needs #21 on main.

Not done: the Phase 1 measurements. They need batching, the metrics and the load
generator on main first, since I measure only from main.

