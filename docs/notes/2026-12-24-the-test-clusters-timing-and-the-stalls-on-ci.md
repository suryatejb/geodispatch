## 2026-12-24: the test clusters' timing, set from the stalls seen on CI (#42)

An AI tool wrote this change and these notes, and ran everything below; I have not
reviewed them. It answers issue #42 (unplanned elections in the tests on CI) as I set
it: record on CI the gaps between ticks and between messages, set the test clusters'
timing so that the worst stall seen can't make a leader step down, leave production at
10 ticks, and plant a fault showing that the old timing fails under a 260 ms stall.

### What a stall does to a leadership

A replica's loop takes Raft's ticks, sends its messages and syncs its log, one at a
time. While it is stalled (a slow sync, or a runner that does not schedule it) it takes
no tick and sends nothing. Two things can then end a leadership:

- a leader that hears from no quorum for one election timeout of its own ticks steps
  down (CheckQuorum): a stalled follower, when it is the only one left, is enough;
- a follower that hears nothing from the leader for its own timeout campaigns: a
  stalled leader is enough. Its shortest wait is about ElectionTicks-2 ticks
  (`Config.ElectionTicks`).

A leader's own snapshot runs on its loop too: it encodes the state, saves and syncs it,
and compacts the log. So a slow snapshot on the leader shows as a gap between the
leader's ticks.

### What is recorded

- `Node.Stalls` gives two things:
  - the longest gap between two ticks of a replica, timed as its loop takes each one;
  - for each other replica in `Config.Peers`, the longest gap between two of its
    messages of the same term, timed as they are handed to `Step`.
- Only messages of one term make a message gap. A sender with nothing to send is then
  mostly not counted: a follower sends to another only around an election, and each
  election that reaches a vote begins a new term. A failed pre-vote does not, so two
  failed pre-vote rounds from one sender can still count as a gap of one term.
- A message without a term is not counted, and does not move its sender's last
  message: Raft sends a forwarded proposal (and a read index) with term 0. Messages from
  a sender that is not one of the other peers are not recorded.
- Every three-replica test cluster of `internal/raftnode` logs its stalls as it ends,
  as a report line. `TestMessagesFollowTheLog` and `TestFailedSyncStopsTheReplica`,
  which build their clusters by hand, do too. The tests that start a group of one do
  not.
- `assignd` prints its stalls as it stops, and its tests report that line. Their
  cleanup now stops a replica still running with a signal, so that it prints them, and
  kills it after 5 s. A gap under half a millisecond prints as `0s`.
- `tools/testgate` prints report lines whether a test passes or not (the same change as
  #21's), so CI's log shows them for every test.
- A message gap within one term also counts the time a test stopped, killed or cut off
  a replica on purpose. So only tick gaps measure stalls everywhere. Message gaps
  measure them only in tests that stop, kill or cut off nothing.

### The stalls seen

All on GitHub Actions' runner, under the race detector. The logs of #21's two runs are
in the evidence folder `ci-fail-logs-20261223T1853Z` (2026-12-23). This change's own
runs are in `ci-51601188464-b3869c2-log.txt`, `ci-51603054480-e12ea60-log.txt`,
`ci-51607969975-56f1ebf-log.txt`, `ci-51611432226-d9bfd29-log.txt` and
`ci-51617148142-c1f8aa0-log.txt` (2026-12-24).
GitHub keeps run logs for a limited time only.

#21's replicas log a late tick in one of two ways:
- as a line's own gap, which ends at the line's time, so its place is known;
- as "the longest" of the late ticks since that replica's previous such line, which
  lies somewhere in that stretch.

So a gap is shown to be at a snapshot install only if it is a line's own gap and the
install falls inside it.

| Where | The longest gaps between two ticks |
|---|---|
| #21's failure test, run 51401152202 (20 ms tick) | 200 to 680 ms on every replica, the leader too, through most of the run. A line's own gap at an install: 2.36 s and 980 ms, each on a follower catching up by a snapshot. 900 ms, the longest of a 7.6 s stretch that includes such an install, so not placed |
| #21's failure test, run 51410154257 (20 ms tick) | 700 ms on replica 2, then the leader, the longest of a 1.6 s stretch with no install. A line's own gap at an install: 1.28 s, 880 ms and 760 ms (twice), each on a follower catching up by a snapshot. 820 ms and 800 ms, each the longest of a stretch that includes an install, so not placed |
| #21's failure test, run 51563746642 | a follower's ticks 100 to 260 ms apart, and its leader stepped down (CheckQuorum): the case on #42 |
| This change, run 51601188464 (41 report lines; tick 10 ms) | 201 ms (`cmd/assignd`'s `TestContendedHistoryIsLinearizable`), except in the two tests that stall a replica on purpose (447 ms and 405 ms) |
| This change, run 51603054480 (42 report lines; ticks 30 and 200 ms) | 201 ms, one tick of the tests about elections' 200 ms tick, except in the three tests that stall a replica on purpose (664 ms, 419 ms and 275 ms) |
| This change, run 51607969975 (46 report lines; ticks 30 and 200 ms) | 389 ms (`TestCutOffLeaderStepsDown`), except in the tests that stall a replica on purpose. Its 700 ms follower stalls showed as tick gaps of 815 ms and 724 ms, and as gaps of 876 ms and 875 ms between the follower's messages to the leader |
| This change, run 51611432226 (46 report lines; ticks 40 and 250 ms) | 251 ms (`TestCutOffLeaderStepsDown` and `TestRejoiningReplicaKeepsTheTerm`, one tick of the tests about elections' 250 ms tick), and 201 ms at the 40 ms tick (`cmd/assignd`'s `TestContendedHistoryIsLinearizable`), except in the tests that stall a replica on purpose. Its 900 ms follower stalls showed as tick gaps of 903 ms (at the production timeout) and 1.803 s (at the test timing), and as gaps of 902 ms between the follower's messages to the leader in both |
| This change, run 51617148142 (46 report lines; ticks 40 and 250 ms) | 251 ms (`TestCutOffLeaderStepsDown` and `TestRejoiningReplicaKeepsTheTerm`, one tick of the tests about elections' 250 ms tick), and 148 ms at the 40 ms tick (`cmd/assignd`'s `TestContendedHistoryIsLinearizable`), except in the tests that stall a replica on purpose. Its 900 ms follower stalls showed as tick gaps of 929 ms (at the production timeout) and 906 ms (at the test timing), and as gaps of 902 ms between the follower's messages to the leader in both |

In this change's runs, every message gap over 1 s was in a test that stops, kills or
cuts off a replica on purpose. The first two runs' gaps were recorded before message
gaps were limited to one term:

- `TestRejoiningReplicaKeepsTheTerm` cuts a follower off for 100 ticks, and its term
  does not change;
- `TestContendedHistoryIsLinearizable` kills each replica in turn and restarts it
  (1.5 to 4.7 s);
- `TestCutOffLeaderStepsDown` and `TestMinorityCannotCommit` cut off the leader;
- `TestAcknowledgedResultsSurviveLeaderLoss` stops the leader.

A follower killed and restarted within one term still shows its downtime as a gap.

Run 51611432226 shows that an injected stall can reach a follower's ticks as more than
one stall. In the case at the test timing, the follower's longest tick gap was 1.803 s,
the length of two of its 900 ms slowed syncs, most likely two that came with no tick
between them. A follower's own tick gap does not bring its election closer: the loop's
ticker drops the ticks it misses, so a stalled follower counts less time, not more. What
counts here is the leader's CheckQuorum, which hears the follower's messages: the
follower's longest gap between two messages to the leader was 902 ms, with the leader's
other follower stopped by the test. CheckQuorum does not slide: at the end of each window
of 50 of its own ticks (2 s here), the leader checks whether it heard from a quorum during
that window, and then starts the next. So a silence under 2 s can't end the leadership; one
of 2 to 4 s ends it only if it covers a whole window; one of 4 s or more always does. Two
stalls with no message between them, about 1.8 s, would keep the leadership. Three, about
2.7 s, would be longer than the window and could end it (anticipated, not yet
encountered). The test does not check that the follower sends between syncs. In run
51607969975, the 700 ms case at the test timing (a 30 ms tick) showed a tick gap of
724 ms, one stall, and in run 51617148142 (CI on c1f8aa0), the 900 ms case at the test
timing (a 40 ms tick by then) showed 906 ms.

### The rule, and the timing

The rule: a follower's shortest wait, (ElectionTicks-2) times the tick, is at least
twice `worstStall`. The factor of two is the same margin as the rule against slow syncs
(`docs/notes/2026-12-24-the-election-timeout.md`), because a stall longer than any seen
yet may come. A leader's CheckQuorum window, ElectionTicks ticks, is longer than that
wait, so it is met too.

`worstStall` is 900 ms: the longest gap between two ticks seen on CI that is not shown
to be at a snapshot install. The 900 ms gap, like the 820 ms and 800 ms ones, lies in a
stretch that includes an install, and may well be at it, but the log cannot show that.
So it counts. Why the gaps shown to be at an install are left out is below.

| Test clusters | ElectionTicks | Tick, before → now | Shortest wait, before → now |
|---|---|---|---|
| `internal/raftnode`, tests not about elections | 50 | 10 ms → 40 ms | 480 ms → 1.92 s |
| `internal/raftnode`, tests about elections (`productionTimeout`) | 10 | 10 ms → 250 ms | 80 ms → 2 s |
| `cmd/assignd` test replicas | 50 | 20 ms → 40 ms | 960 ms → 1.92 s |

Twice 900 ms is 1.8 s. The 40 ms tick meets that with 120 ms to spare, and the 250 ms
tick with 200 ms.

The tests about elections keep production's 10 ticks, so what they check (when an
election timeout fires) is counted in ticks as in production. Only their tick is longer.

### Why the gaps at a snapshot install are left out (my question)

Six of #21's gaps, from 760 ms to 2.36 s, are shown to be at an install: each is a
line's own gap, on a follower that was catching up by a snapshot, and the
install falls inside it. That replica's loop was writing and syncing the state it was
sent, by design. The AI tool left these gaps out of `worstStall`, for these reasons:

- The installing replica is a follower behind the leader. In #21's runs, the leader
  still had the third replica, so a quorum without it.
- A follower's stall ends a leadership only when the leader has no other follower to
  hear from.
- In both runs, no replica other than the installing one had a gap over 700 ms, the
  leaders included. In the subtests where the log names the leader, it was never the
  installing replica.

What this does not show:
- That a leader's own snapshot is never as slow. The installs (indexes 2,080 to 2,600)
  show that the leaders took snapshots at or after those indexes, but not when.
- What happens in a test whose quorum hangs on a replica installing a snapshot, while
  the third replica is stopped. No test does that now, and #21's failure test is the
  one to watch.

My instruction was "the worst observed stall". The worst observed is 2.36 s, so leaving
these gaps out is my decision to make, not the change's. Covering them would take a
shortest wait of 4.72 s:
- 50 ticks at a 100 ms tick, or 10 ticks at 600 ms for the tests about elections;
- tests that wait for elections about two and a half times slower than now.

This is one of the block's questions to me.

### Production, and #21

Production is unchanged: 10 ticks at `assignd`'s 100 ms tick, a shortest wait of
800 ms. That is under the 1.8 s the rule asks of the test clusters, so production does
not meet the rule they meet. The stalls were seen on CI's shared runners under the race
detector, not on the machines production will run on. Whether production's timing
withstands its own machines' stalls is to be measured there, by Phase 1's failover
measurement and the later phases.

The tests about elections now wait two and a half times as long as production in wall
time: 2 to 4.75 s per election, against 0.8 to 1.9 s. `#21`'s two tests about elections
in `cmd/assignd` will need the same 250 ms tick when it merges main in. Its failure test
measures write unavailability after a leader is killed, so any figure it reports must
name the timing it ran at. A figure at the 250 ms tick is not production's failover
time.

### What it costs

The tests wait longer for elections:
- a cluster's first leader takes about 2 to 4 s at the 40 ms tick (0.5 to 1 s before);
- the tests about elections take 2 to 4.75 s per election;
- `TestRejoiningReplicaKeepsTheTerm` cuts a follower off for 100 ticks, five to ten
  election timeouts, now 25 s.

The AI tool ran the `internal/raftnode`, `cmd/assignd` and `tools/testgate` tests on my
laptop (WSL 2, 16 CPUs, `-p 2`, the race detector):
- 48 s before the timing changed;
- 3 min 15 s at the 30 ms and 200 ms ticks, with the 700 ms cases;
- 3 min 58 s at the 40 ms and 250 ms ticks, with the 900 ms cases, while another
  planted-fault run shared the laptop.

Three tests change with the tick, keeping what they check:

- `TestSlowSyncsStartNoElection` slows the leader's syncs to 900 ms (220 ms before).
  Twice 900 ms is under 1.92 s, so 50 ticks still keep the leadership. Its planted
  fault, production's 10 ticks at the test tick (a longest wait of 760 ms), still loses
  it.
- `TestCutOffLeaderStepsDown` bounds how long a cut-off leader takes to give up at
  three election timeouts of its timing, 7.5 s. Before, the bound was 3 s at a 100 ms
  timeout, thirty timeouts. So the bound is now tighter in ticks and looser in seconds.
- `TestStallsAreRecorded` (new) slows every leader sync during one update to 400 ms,
  under the 1.92 s.

### The tests and planted faults

- `TestAStalledFollowerKeepsTheLeader` runs three replicas. One is stopped, so the
  leader hears from a quorum only through the other, whose syncs are slowed. It makes
  ten updates and checks the term and the leader after each. It has three cases:
  - 260 ms, the longest tick gap of the follower whose stall ended a leadership in
    #21's CI run 51563746642, at production's 10 ticks and the 250 ms tick. The planted
    fault old-election-timing (the tests about elections back at the 10 ms tick) fails
    it at the first update: the leader steps down.
  - `worstStall`, 900 ms, at the same timing. old-election-timing-worst shows it fails
    at the 10 ms tick.
  - `worstStall` at the test clusters' 50 ticks and 40 ms tick. test-tick-at-ten shows
    it fails at a 10 ms tick, and config-ignores-election-ticks that its check of each
    replica's own timing works.
- Planted faults also show that the test's guards work: no stall (the follower not
  slowed, or the stopped replica slowed instead), and stalls outside the updates' path.
- `TestTheTestTimingWithstandsTheWorstStall` checks the rule for both timings, and
  `TestTestReplicasRunAtFiftyTicks` for `cmd/assignd`'s.
- `TestStallsAreRecorded` and `TestStallsNeedTwoOfEach` check the recording: the
  longest gap is kept, not the last; a message gap needs one term, a term other than 0,
  and one of the other peers. `TestStallsLine`, `TestLastFlag` and `TestThreeReplicas`
  check `assignd`'s line.
- My answer 3: `TestMessagesFollowTheLog` keeps 50 ticks but now forces three elections
  while its links lose messages (a MsgTimeoutNow to a follower, as #37's test does). It
  fails if the votes it checked came from fewer than four elections, one per term. The
  planted fault one-election (no election forced) fails it.

The planted faults, each run three times from a clean clone, are in the pull request's
description.

### Not shown

- What stalls the CI runner: a slow disk, or a runner that does not schedule the
  replicas' goroutines. The recording says how long, not why.
- That 900 ms is the worst CI can do. It is only the worst seen in the runs recorded so
  far. The report lines of every later run add to them; a longer gap means a new
  `worstStall` and new timing.
