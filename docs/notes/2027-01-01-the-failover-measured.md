## 2027-01-01: the failover measured, and #52 judged against the 2-second target

An AI tool made this measurement, wrote this change and these notes; I have not reviewed
them. The rules were decided before the runs, in
[the failover notes](2027-01-01-the-failover-measured-at-productions-timing.md).

### The measurement

- **Who ran it, where:** the AI tool ran `bench/failover.sh` once, from a clean copy of
  `main` at 708bc99 (PR #75's merge), on my laptop under WSL 2, on 2027-01-01 from
  18:03:59 UTC. Nothing else was running. Before it, WSL had 6,427 MiB of memory
  available, and the load average was 0.00. It ran under the sleep check (`tools/timed.sh`),
  whose verdict was VALID: the wall, monotonic and Windows clocks agreed over the
  4 min 7 s call. The replicas and the test ran on CPUs 0–7 of 16.
- **Result:** all 10 runs count; writable again in 1.66 s at the median and 1.88 s at the
  longest, so the target (within 2 s in every run) is met, and every client could write
  again within 2 s in every run. The numbers and charts are in
  [the results](../results.md#leader-failover).
- **One attempt:** the evidence folder's failover records held only this measurement's
  attempt, so `attempts.md` lists one, marked as the one reported.

### The committed copy was made again from the records

`failover.sh` writes each run's records to the evidence folder, on the Windows drive, and
at its end copies them into its clone's `bench/results/phase1-failover`, with the summary
and the list of attempts. The clone was in WSL's `/tmp`, which was found emptied at about
18:12 UTC; the call had ended at 18:08, and the system folders in `/tmp` were dated 18:09.
That removed the clone before its copy was taken. So the AI tool made the copy again the
way `failover.sh` makes it: in WSL, it copied the records of 708bc99 from the evidence
folder with `cp -r` (as the runner does), then ran `bench/summarize_failover.py` on them
and its `--attempts` with the default folder. The summary it made is, line for line, the
summary `failover.sh` printed at the end of the call (saved in the evidence folder). No
number was changed.

### #52 judged against the 2-second target

[#52](https://github.com/suryatejb/geodispatch/issues/52) says that a replica installs a
leader's snapshot inside its own loop, so it neither ticks nor answers while it
installs. On CI, such installs stalled a replica for up to 2.36 s. The question was
whether that stops the failover target being met.

- In every run, the restarted follower installed one snapshot (at an index between 2,064
  and 2,350), 156 to 829 ms after its restart. In that start, its longest gap between two
  ticks was 124 to 134 ms, against a 100 ms tick. The killed leader's restart, later in
  each run, also installed a snapshot (at an index between 3,772 and 4,788), and had 124
  to 136 ms. The stopped follower's first start, which installed nothing, had 101 to
  103 ms; it ended before the leader's log was compacted past it (and before the kill
  and the election). The logs have no
  other start without an install: the killed leader's first start has no report (it was
  killed with SIGKILL), and the third replica, never killed or restarted, has no report line in any
  run, for a reason not yet established. So, within each run, the two starts with an
  install had gaps 23 to 35 ms longer than the one start without; both ran after the kill or across it, so
  these runs cannot tell the install apart from the rest of a restart's catching up or
  from the failover itself. (The first version of these notes quoted 101 to 103 ms for the
  restarted follower: it took the first start's line for the restart's. The review of
  this change found it; each line in the runs' logs names its start. The answer to that
  review then implied that the killed leader's restart installed nothing; the AI tool
  found from the same logs, before the next review, that it installed a snapshot too.)
- Gaps between messages were longer. Apart from the killed leader's silence until its
  restart (7.0 to 7.5 s, seen in runs 2, 8 and 10; in the other runs no reported line
  shows it), the longest were in run 6, where replicas 1 and 2 heard nothing from each
  other for 704 and 705 ms, and in run 8, where replica 1 heard nothing from replica 2
  for 1.165 s. Replica 1's gaps are in the killed leader's restart, which came wholly
  after the kill. Replica 2's 704 ms gap in run 6 is in the restarted follower's start,
  which spans the kill, and the lines have no times, so when it fell is not known; that
  it matches the 705 ms gap suggests after the kill, but that is inferred. None of them
  is explained.
- The test cannot show an install during a failover: it sends its first write to the
  restarted follower only after it sees the install (and 500 ms more), and kills the
  leader only after that write is answered. So in every run the install was over before
  the kill.
- The snapshots' size is not recorded; only their index is. #52's stalls of up to 2.36 s
  came from this same failure test, on CI's machines, so the difference from CI is more
  likely the machine than the state.

**My judgement, as the AI tool drafted it for me, within that limit:** #52 did not stop
the target being met in this measurement. Because the test orders the install before the
kill, this measurement cannot say whether an install under way during a failover would
delay it; I judge #52 not needed for Phase 1's failover target as the outline defines it
(a leader killed under load), and it stays open, because its cause is still there. On a
slower machine like CI's, an install's stall could approach the election timeout, and a
follower installing when the leader dies could delay the election. It should be fixed
before a phase measures failover on slower machines or with larger state. That is an
expectation (anticipated, not yet encountered), not a measured result.

### The batching mode

The runs do not record whether the replicas ran batched
([#81](https://github.com/suryatejb/geodispatch/issues/81)). The runner refuses
`GEODISPATCH_TEST_BATCH`, and the failure test checks, when each replica stops, that its
flag and raftnode's start line say batched. The start line is checked only for a
replica whose output has it (`assignd: id=`). A run with such a replica that was not
batched would have failed, and all 10 passed. Every replica in the failure test stops
through that check, but it is known to have run only for the replicas that reported: the
replica that was never killed or restarted never reports, and if its stop-time check did not run, its batch check did
not either. So the replicas that reported ran batched: inferred from the test's code, not
recorded.

### The charts

- The timeline's labels for the new leader's line and the first write answered were
  drawn over each other: the two came within 41 ms of each other in every run. Each label
  is now one line, a step higher than the one before, and each line has a dash of its
  own; at this scale, two lines about 17 ms apart (run 8's) still draw as one.
- The catch-up chart's label for the curve sat across the marks at its end. The curve is
  now named on the vertical axis. The label for the first write's sending is to the left
  of its line, since the answer's line comes just after it.
- The AI tool saw the first two when it looked at the charts drawn from the measurement,
  before they were committed; the review found the others. No number in them changed.

### The CI check of the committed results

`bench/check_failover_results.sh`, run in CI's bench job, fails if a committed run does
not count or the target is unjudged, if the committed summary is not what
`bench/summarize_failover.py` makes from the committed run files, or if `attempts.md`
does not say it covers the default evidence folder, or if its reported row (the summary's
commit, marked) is not the row `bench/summarize_failover.py --attempts` makes from the
committed records. It does not check the numbers quoted in `docs/results.md` or drawn in
the charts. Of `attempts.md` it checks only the reported row: rows for other attempts,
which the committed records cannot give back, could be added or removed and it would
still pass. Two of its failure branches (no temporary folder; the row not made again)
guard against the machine, a failed copy or a failed Python call, and have no planted
fault. This is the check the failover notes promised for this change.

### The known-bad inputs

Planted in the committed results, one at a time, each committed in a clean copy: a number
edited in `summary.md`, one edited in `summary.json`, a run file's time edited, a run
marked as failed, the list of attempts said to come from a folder set by
`FAILOVER_EVIDENCE`, the reported attempt left unmarked, its count edited, and the
attempt's start time edited. Each must fail the check with the message named for it.

### Not in this change

- The rest of Phase 1's measurements (commit latency, assignments/s and the
  latency-versus-rate curve, snapshot time). They wait for PR #78, which fixes gaps in
  the Phase 1 runner (#77).
- The terminal output beside the failover chart (the docs-capture tool waits for my
  decision on its self-test).
- The Phase 1 update to `docs/fault-report.md`, once the Phase 1 measurements are done.
