## 2026-12-23: a follower cut off from every replica, not only its leader

An AI tool made this change and ran everything below, and I have not reviewed it. I set
the rule it follows: a flaky test is a bug until shown otherwise.

### The failure

`TestAbandonedProposalsAreForgotten` failed once, in the CI run of #21's commit f864da3
(a raftnode test that #21 does not change):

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
ticks, so their loops were slowed, likely by slow syncs on a loaded CI runner.

Run 100 times under -race on two CPUs with four busy loops, on #21's commit f864da3 and
on main as of c05522d (before #35 and #23 merged)
(`evidence/2026-12-23/flake-abandoned-load-f864da3-...` and `-c05522d-...`), the test
passed every time: the failure did not reproduce here.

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
leader changes while that test runs, it still fails: with "the leader changed; the
proposal's outcome is unknown" if a proposal is waiting at that moment, or at its own
check that the leader stayed the same. What the fix rules out is a forwarded proposal
being committed, so a failure now names the leader change instead of a commit that should
not have happened. Inferred, not checked against a log: the cut now also loses the
follower's votes, so an election that the follower's vote decides can no longer be won
through it; a leader that steps down on its own, by CheckQuorum, is not ruled out.

What made the leader change is still unknown. On 2026-12-23 two other tests in
`internal/raftnode` failed in CI on a change of term, a sign of an unplanned election, on
a pull request that changed no Go code (#36, CI run 51451189699, first attempt): one
with "the leader changed; the proposal's outcome is unknown", which the node reports
when the leader or the term changes, and one whose replica kept the same leader while
its term moved from 2 to 4. I'm treating unplanned elections in these tests in CI as an
open problem of their own, listed in the evening entry of 2026-12-23.

### Checks

- Planted faults in the new test, each alone, 3 runs each, from a clean copy
  (`evidence/2026-12-23/proofs-abandon4-*`):
  - with the old single-link cut, and with the helper cutting only the link to the
    follower's leader of the moment, it fails with "a proposal forwarded to the new
    leader over a cut link was committed, want the deadline";
  - without the `MsgTimeoutNow`, with "the leadership did not move";
  - with the leadership handed back right after the move, with "replica 1 leads after
    the move, not 3" (the replica numbers vary);
  - with the leadership handed back while a proposal waits, with "a proposal over a cut
    link ended with ... the proposal's outcome is unknown, want the deadline";
  - with the leadership handed back between two proposals, with "the leader changed
    again".
- The three tests, 100 runs each under -race on two CPUs with four busy loops, all passed
  (`evidence/2026-12-23/abandoned-load-*`; the run on the final commit is the one that
  counts).
