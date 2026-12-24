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
  not counted: a follower sends to another only in an election, and each election
  begins a new term. Messages from a sender that is not one of the other peers are not
  recorded.
- Every three-replica test cluster of `internal/raftnode` logs its stalls as it ends,
  as a report line. `TestMessagesFollowTheLog` and `TestFailedSyncStopsTheReplica`,
  which build their clusters by hand, do too. The tests that start a group of one do
  not.
- `assignd` prints its stalls as it stops, and its tests report that line. Their
  cleanup now stops a replica still running with a signal, so that it prints them, and
  kills it after 5 s.
- `tools/testgate` prints report lines whether a test passes or not (the same change as
  #21's), so CI's log shows them for every test.
- A message gap within one term also counts the time a test stopped, killed or cut off
  a replica on purpose. So only tick gaps measure stalls everywhere. Message gaps
  measure them only in tests that stop, kill or cut off nothing.

### The stalls seen

All on GitHub Actions' runner, under the race detector. The logs of #21's two runs are
in the evidence folder `ci-fail-logs-20261223T1853Z` (2026-12-23). This change's own
runs are in `ci-51601188464-b3869c2-log.txt` and `ci-51603054480-e12ea60-log.txt`
(2026-12-24). GitHub keeps run logs for a limited time only.

| Where | The longest gaps between two ticks |
|---|---|
| #21's failure test, run 51401152202 (20 ms tick) | 200 to 680 ms on every replica, the leader too, through most of the run. Longer only at a snapshot install: 2.36 s and 980 ms, each on a replica that had just restarted and was catching up, and 900 ms, the longest in a 7.6 s stretch that began with such an install (the log gives only the longest gap of each stretch) |
| #21's failure test, run 51410154257 (20 ms tick) | up to 700 ms, on replica 2 in the `leader_killed` subtest, at no install. Longer only at a snapshot install: 1.28 s, 880 ms, 820 ms, 800 ms and 760 ms, each on a replica that had just restarted |
| #21's failure test, run 51563746642 | a follower's ticks 100 to 260 ms apart, and its leader stepped down (CheckQuorum): the case on #42 |
| This change, run 51601188464 (41 report lines) | 201 ms (`cmd/assignd`'s `TestContendedHistoryIsLinearizable`), except in the two tests that stall a replica on purpose (447 ms and 405 ms) |
| This change, run 51603054480 (42 report lines) | 201 ms, one tick of the tests about elections' 200 ms tick, except in the three tests that stall a replica on purpose (664 ms, 419 ms and 275 ms) |

In both of this change's runs, every message gap over 1 s was in a test that stops,
kills or cuts off a replica on purpose. Those gaps were recorded before message gaps
were limited to one term:

- `TestRejoiningReplicaKeepsTheTerm` cuts a follower off for 20 s;
- `TestContendedHistoryIsLinearizable` kills each replica in turn and restarts it
  (1.5 to 4.7 s);
- `TestCutOffLeaderStepsDown` and `TestMinorityCannotCommit` cut off the leader;
- `TestAcknowledgedResultsSurviveLeaderLoss` stops the leader.

A follower killed and restarted within one term still shows its downtime as a gap.

### The rule, and the timing

The rule: a follower's shortest wait, (ElectionTicks-2) times the tick, is at least
twice `worstStall`. The factor of two is the same margin as the rule against slow syncs
(`docs/notes/2026-12-24-the-election-timeout.md`), because a stall longer than any seen
yet may come. A leader's CheckQuorum window, ElectionTicks ticks, is longer than that
wait, so it is met too.

`worstStall` is 700 ms: the longest gap between two ticks seen on CI, except for gaps at
a snapshot install. Why the installs are left out is below.

| Test clusters | ElectionTicks | Tick, before → now | Shortest wait, before → now |
|---|---|---|---|
| `internal/raftnode`, tests not about elections | 50 | 10 ms → 30 ms | 480 ms → 1.44 s |
| `internal/raftnode`, tests about elections (`productionTimeout`) | 10 | 10 ms → 200 ms | 80 ms → 1.6 s |
| `cmd/assignd` test replicas | 50 | 20 ms → 30 ms | 960 ms → 1.44 s |

Twice 700 ms is 1.4 s. The 30 ms tick meets that with 40 ms to spare, and the 200 ms tick
with 200 ms.

The tests about elections keep production's 10 ticks, so what they check (when an
election timeout fires) is counted in ticks as in production. Only their tick is longer.

### Why the snapshot installs are left out (my question)

Every gap over 700 ms in #21's two runs came as a replica that had just restarted
installed a snapshot sent by the leader (the 900 ms one, in a stretch that began with
such an install). Up to 2.36 s, that replica's loop was writing
and syncing the state it was sent, by design. The AI tool left these gaps out of
`worstStall`, for these reasons:

- The installing replica is a follower behind the leader. In #21's runs, the leader
  still had the third replica, so a quorum without it.
- A follower's stall ends a leadership only when the leader has no other follower to
  hear from.
- The leader's own snapshots are inside its tick gaps, because they run on its loop. A
  replica installs the leader's latest snapshot, so the installs at indexes 2,080 to
  2,520 show that the leaders took snapshots then. At no install was a tick gap longer
  than 700 ms, on any replica, the leaders included.

What this does not cover: a test whose quorum hangs on a replica installing a snapshot,
while the third replica is stopped. No test does that now, and #21's failure test is
the one to watch.

My instruction was "the worst observed stall". The worst observed is 2.36 s, so leaving
the installs out is my decision to make, not the change's. Covering them would take a
shortest wait of 4.72 s:
- 50 ticks at a 100 ms tick, or 10 ticks at 600 ms for the tests about elections;
- tests that wait for elections about three times slower.

This is one of the block's questions to me.

### Production, and #21

Production is unchanged: 10 ticks at `assignd`'s 100 ms tick, a shortest wait of
800 ms. That is under the 1.4 s the rule asks of the test clusters, so production does
not meet the rule they meet. The stalls were seen on CI's shared runners under the race
detector, not on the machines production will run on. Whether production's timing
withstands its own machines' stalls is to be measured there, by Phase 1's failover
measurement and the later phases.

The tests about elections now wait about twice as long as production in wall time:
1.6 to 3.8 s per election, against 0.8 to 1.9 s. `#21`'s two tests about elections in
`cmd/assignd` will need the same 200 ms tick when it merges main in. Its failure test
measures write unavailability after a leader is killed, so any figure it reports must
name the timing it ran at. A figure at the 200 ms tick is not production's failover
time.

### What it costs

The tests wait longer for elections:
- a cluster's first leader takes about 1.5 to 3 s at the 30 ms tick (0.5 to 1 s
  before);
- the tests about elections take 2 to 4 s per election;
- `TestRejoiningReplicaKeepsTheTerm` cuts a follower off for 100 ticks, five to ten
  election timeouts, now 20 s.

The AI tool ran the `internal/raftnode`, `cmd/assignd` and `tools/testgate` tests on my
laptop (WSL 2, 16 CPUs, `-p 2`, the race detector):
- 48 s before the timing changed;
- 2 min 39 s with the first version of this change;
- 3 min 15 s with this version, which adds the two worst-stall cases.

Three tests change with the tick, keeping what they check:

- `TestSlowSyncsStartNoElection` slows the leader's syncs to 650 ms (220 ms before).
  Twice 650 ms is under 1.44 s, so 50 ticks still keep the leadership. Its planted
  fault, production's 10 ticks at the test tick (a longest wait of 570 ms), still loses
  it.
- `TestCutOffLeaderStepsDown` bounds how long a cut-off leader takes to give up at
  three election timeouts of its timing, 6 s. Before, the bound was 3 s at a 100 ms
  timeout, thirty timeouts. So the bound is now tighter in ticks and looser in seconds.
- `TestStallsAreRecorded` (new) slows every leader sync during one update to 400 ms,
  under the 1.44 s.

### The tests and planted faults

- `TestAStalledFollowerKeepsTheLeader` runs three replicas. One is stopped, so the
  leader hears from a quorum only through the other, whose syncs are slowed. It makes
  ten updates and checks the term and the leader after each. It has three cases:
  - 260 ms, the longest tick gap of the follower whose stall ended a leadership in
    #21's CI run 51563746642, at production's 10 ticks and the 200 ms tick. The planted
    fault old-election-timing (the tests about elections back at the 10 ms tick) fails
    it at the first update: the leader steps down.
  - `worstStall`, 700 ms, at the same timing.
  - `worstStall` at the test clusters' 50 ticks and 30 ms tick.
- Planted faults also show that the test's guards work: no stall (the follower not
  slowed, or the stopped replica slowed instead), and stalls outside the updates' path.
- `TestTheTestTimingWithstandsTheWorstStall` checks the rule for both timings, and
  `TestTestReplicasRunAtFiftyTicks` for `cmd/assignd`'s.
- `TestStallsAreRecorded` and `TestStallsNeedTwoOfEach` check the recording: the
  longest gap is kept, not the last; a message gap needs one term and one of the other
  peers. `TestStallsLine`, `TestLastFlag` and `TestThreeReplicas` check `assignd`'s
  line.
- My answer 3: `TestMessagesFollowTheLog` keeps 50 ticks but now forces three elections
  while its links lose messages (a MsgTimeoutNow to a follower, as #37's test does). It
  fails if the votes it checked came from fewer than four elections, one per term. The
  planted fault one-election (no election forced) fails it.

The planted faults, each run three times from a clean clone, are in the pull request's
description.

### Not shown

- What stalls the CI runner: a slow disk, or a runner that does not schedule the
  replicas' goroutines. The recording says how long, not why.
- That 700 ms is the worst CI can do. It is only the worst seen in the runs recorded so
  far. The report lines of every later run add to them; a longer gap means a new
  `worstStall` and new timing.
