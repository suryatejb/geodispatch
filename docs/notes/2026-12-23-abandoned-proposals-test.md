## 2026-12-23: a follower cut off from every replica, not only its leader

An AI tool made this change and ran everything below, and I have not reviewed it. I set
the rule it follows: a flaky test is a bug until shown otherwise.

### The failure

`TestAbandonedProposalsAreForgotten` failed once, in the CI run of #21's commit f864da3.
#21 does not change the test, but it does change the code under it: its
`internal/raftnode/node.go` logs each replica's term, slow ticks and slow log writes,
which main's does not. The failure was seen on that code, not on main's:

    node_test.go:880: a proposal whose forward was lost: <nil>, want the deadline

The test cuts a follower's link to the leader, then has the follower propose with a short
deadline, expecting each forwarded proposal to be lost. `<nil>` means one was committed.
The test's log in that run shows a leader change: replica 1 the leader at term 2, then
replica 3 at term 3. The likely course, inferred from the code and not reproduced: the
follower learned of the new leader, forwarded its next proposal to replica 3 over a link
the test had not cut, and that proposal was committed. A replica's proposal still waiting
when the leader changes ends with `ErrOutcomeUnknown`, not with a result, so the one that
succeeded was most likely made after the follower knew the new leader. What made the
leader change in that run is not known. A lead, inferred and not shown: just before the
change, around the term 2 election, all three replicas logged a log write and sync of 29
to 31 ms and 30 ms between two ticks, against a 10 ms tick and an election timeout of 10
ticks, so their loops were slowed, likely by slow syncs on a loaded CI runner. The
times on those log lines are when testgate printed them, not when they were logged:
testgate holds a test's output and prints it only once the test has failed (the test
ran 0.65 s; its lines span 0.10 s). Only their order and the durations they report can
be used.

Run 100 times under -race on two CPUs with four busy loops, on #21's commit f864da3 and
on main as of c05522d (before #35 and #23 merged)
(`evidence/2026-12-23/flake-abandoned-load-f864da3-...` and `-c05522d-...`), the test
passed every time: the failure did not reproduce here. The run on f864da3 covers #21's
logging in `node.go`; the one on c05522d does not.

### The fix

A new test helper, `cutOff`, loses everything the follower sends to every other replica,
whichever of them leads; the follower still hears them, so it still knows the leader.
`TestAbandonedProposalsAreForgotten` and `TestProposeTimeoutBoundsAWait`, which cut the
same single link, now use it. Neither test's assertions changed.

A new test, `TestForwardsAreLostWhicheverReplicaLeads`, makes the leader change happen
every run: after the cut, it hands the third replica a `MsgTimeoutNow`, as etcd Raft's own
leadership transfer does, waits until every replica names it the leader, and then has the
follower propose. With the old single-link cut, its proposals reach the new leader. The
test turns the periodic expiry off, so that the old leader's log cannot get ahead of the
third replica's and refuse it the vote; so it does not check that the proposals are then
forgotten, which the first test still does.

### What the fix does not do

It does not make `TestAbandonedProposalsAreForgotten` immune to a leader change. If the
leader changes while that test runs, or the follower loses track of the leader, it still
fails: with "the leader changed; the proposal's outcome is unknown" if a proposal is
waiting at that moment; with "the proposal was dropped" if the follower knows no leader
when it proposes (between a term change and the new leader's first message, or while it
seeks votes after missing heartbeats, even with no change of leader in the end); or at
its own check that the leader stayed the same. What the fix rules out is a forwarded
proposal being committed, so a failure now names a leader change or a lost leader
("outcome unknown", "dropped", or the check that the leader stayed the same) instead of
a commit that should not have happened. Inferred, not checked against a log: the cut now also loses the
follower's votes, so an election that the follower's vote decides can no longer be won
through it; a leader that steps down on its own, by CheckQuorum, is not ruled out.

What made the leader change is still unknown. On 2026-12-23 two other tests in
`internal/raftnode` failed in CI with signs of an unplanned election, on a pull request
that changed no Go code (#36, CI run 51451189699, first attempt): one with "the leader
changed; the proposal's outcome is unknown", which the node reports on a change of
leader or of term without saying which, and one whose replica kept the same leader while
its term moved from 2 to 4. I'm treating unplanned elections in these tests in CI as an
open problem of their own, listed in the evening entry of 2026-12-23.

### Checks

- Planted faults in the new test, each alone, 3 runs each, from a clean copy
  (`evidence/2026-12-23/proofs-abandon5-20261223T2254Z`, on 9244d92, 7 of 7):
  - with the old single-link cut, and with the helper cutting only the link to the
    follower's leader of the moment, it fails with "a proposal forwarded to the new
    leader over a cut link was committed, want the deadline";
  - without the `MsgTimeoutNow`, with "the leadership did not move";
  - with the leadership handed back right after the move, with "replica N leads after
    the move, not M";
  - with the cut replica no longer hearing the new leader, with "no leader among", from
    the helper that waits until every replica names the same leader;
  - with the leadership handed back while a proposal waits, with "a proposal over a cut
    link ended with ... the proposal's outcome is unknown, want the deadline";
  - with the leadership handed back between two proposals, with "the leader changed
    again".
- The helper the tests wait on for a leader, `c.leader()`, compared a replica's leader
  with the leader only for the replicas it read after the leader, so it could return
  while the cut replica, read before the new leader, still named the old leader. It now
  reads every status first and requires every replica to name the same leader. With
  it, the whole package, all 44 of its tests, passed 5 times of 5 under -race on two
  CPUs with four busy loops
  (`evidence/2026-12-23/package-load-9244d92-20261223T2306Z`).
- The three tests, 100 runs each under -race on two CPUs with four busy loops, all passed
  on 9244d92 (`evidence/2026-12-23/abandoned-load-9244d92-20261223T2256Z`).
