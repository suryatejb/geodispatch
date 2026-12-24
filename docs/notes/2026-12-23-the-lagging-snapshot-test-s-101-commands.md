## 2026-12-23: the lagging-snapshot test's 101 commands

An AI tool wrote this, and I have not reviewed it.

On 2026-12-23 at 06:30 UTC, CI's race job failed
`TestLaggingReplicaCatchesUpFromASnapshot` on a change to the notes alone: "a replica
applied 101 commands, want 100" (`2026-12-23/flake-lagging`). The test, which took
0.98 s in that run, stops a follower, sends 100 updates, and checks that every replica
ends having applied exactly 100 commands. I asked for one thing to be ruled out before
anything else: a command applied twice.

The test can send a 101st command itself. Its updates went through `proposeRetrying`,
which sends the same update again when a try's outcome is unknown: when the try's 500 ms
(50 ticks) run out, or when the leader changes while it waits (`ErrOutcomeUnknown`). In
either case the first try can already be in the leader's log, and still be committed.
The try sent after it is then a second entry. The first is applied and updates the
vehicle. The second finds the seq already applied and is refused (`STALE_SEQ`), which
`proposeRetrying` accepts after an unknown outcome. The vehicle is right, and the log
holds 101 commands. From outside, the test cannot tell a first try in the log from one
that never got there: both end with the same error.

The state machine's own guard does not rule out a double apply: raftnode numbers the
commands it hands the machine itself, so an entry raftnode applied twice would reach the
machine as a new command, and be refused as `STALE_SEQ` in the same way. What rules it
out, in a reproduction, is a log of each apply. The AI tool ran this on my laptop, on
main with a diagnostic patch that was never committed. The patch made one log sync,
before the 51st update, take 700 ms longer, and logged every try of that update, and
every apply of it with its Raft entry. Under the race detector, in 20 runs
(`2026-12-23/flake101-mechanism2-20261223T1746Z`), the update's first try ran out of time
every time, and no try ended with `ErrOutcomeUnknown` (a leader change). In 15 runs the
try sent again was refused, the update was in two Raft entries on both running replicas,
and both replicas applied 101 commands. In the other 5 it was answered `OK`, the update
was in one entry, and they applied 100. No replica applied the same entry twice in any
run. An earlier set of 10 runs without the race detector, and without the entry log, gave
both outcomes: 2 applied 101 commands and 8 applied 100
(`2026-12-23/flake101-mechanism-20261223T1740Z`).

What happened on CI is inferred, not shown: the failed run printed nothing else. Only the
time-out path is reproduced, and a 500 ms wait fits in that run's 0.98 s only just. (A run
here took 1.23 to 1.35 s, its 700 ms stall included; runs without the stall were not
timed.) The leader-change path needs no 500 ms wait, only an election. Either way, by
inference, the 101st command is the test's own retry, and the fix below covers both
paths. The failure did not come back on my laptop without the stall: the test passed 100
times under the race detector on two CPUs shared with four busy loops
(`flake101-load1-20261223T1731Z`), and 200 times on one CPU shared with six
(`flake101-load2-20261223T1733Z`). Those runs had the diagnostic patch, which adds a
little work to every apply.

The fix is in the test, and the check stays as it is. `lagBehindASnapshot`, which both
lagging-snapshot tests use, now sends each update once through `c.propose`, as
`TestReplicasAgree` does for its exact count. That helper sends again only an update
Raft dropped, which leaves no entry. Any other error, a time-out or a leader change
included, fails the test there with its reason. So the count of 100 is exact. The tests
are stricter than before. A leader change while an update waits, or a try that takes 5 s,
now fails them, where it was absorbed before. (A leader change between two updates does
not: the old leader forwards the next one.) Such a failure says what happened, instead of
showing up later as a 101st command. On the branch itself, from a clean copy, the two
lagging-snapshot tests and the new test each passed 100 times under the race detector on
one CPU shared with six busy loops (`2026-12-23/lagcount-load-b64070f-20261223T1748Z`).
That run was before the last changes to the new test, which end the wait early when the
first try ends, give the try its own 30 s deadline (it used to end after the cluster's
`ProposeTimeout`), check the leader, term and applied count before the try is given up
instead of after, and change comments. They leave the lagging-snapshot tests as they
were. The pull request's description gives the same load run on the final commit.

- `TestAnUpdateSentAgainWhileInFlightIsAppliedOnce` pins the mechanism without timing.
  While it drops the followers' acknowledgements of appends (their heartbeats keep the
  leader in place), it proposes an update and gives the try up once the leader waits on
  it. A replica waits on a proposal once Raft took it, which on the leader means into its
  log, and the test then checks that the leader, the term and the applied count did not
  move. Then the acknowledgements flow again and the same update is sent again. It must
  be refused as `STALE_SEQ`, the replicas must apply exactly two commands more, and the
  vehicle must be held as updated once.
- Planted faults, each run three times from a clean clone, each run having to fail with
  the fault's message: the machine taking an update whose seq is not above the last (the
  update sent again applied twice); the machine changing a vehicle while it refuses a
  stale update; one command more in the lagging replica's log than the 100 updates;
  raftnode applying each committed entry a second time, as the next command; the
  lagging tests' updates all naming the same vehicle (the second refused); the hold
  dropping nothing, so the try commits; a given-up try answered as an unknown outcome
  instead of canceled; the hold dropping the heartbeats' answers too, with a wait of 60
  ticks before the check, so the leader steps down; the leader never reporting the try
  as waiting; the first update refused; and the count before the try read before the
  first update, so the applied count read while held differs from the one read before.
  Their results are in the pull request's description.
- The same retry can make other tests' exact checks wrong. The tests that use
  `proposeRetrying` are `TestReplicasAgreeOverABadNetwork`, `TestMessagesFollowTheLog`,
  `TestCutOffLeaderStepsDown`, `TestAProposalCoveredByASnapshotIsAnswered`,
  `TestTooLargeStateIsNotSnapshotted`, and the lagging-snapshot test for its last update.
  After their retries, the first five check the commands applied only as lower bounds
  (`settle`). The one exact check among them, in
  `TestAProposalCoveredByASnapshotIsAnswered`, is on the replica held back, which applies
  nothing while the retries run. The lagging-snapshot test's last check is a lower bound
  too (`settle(101)`). `proposeRetrying` stays in those tests.
  The exact counts are in `TestReplicasAgree` (40, through `c.propose`), the
  lagging-snapshot test (100) and the new test.

