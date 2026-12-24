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

So the gaps that matter are those between two ticks and between two messages.

### What is recorded

- `Node.Stalls` gives the longest gap between two ticks of a replica, timed as its loop
  takes each one, and, for each other replica, the longest gap between two of its
  messages, timed as they are handed to `Step`.
- The `internal/raftnode` test clusters log them at the end of every test, as a report
  line. `assignd` prints them as it stops, and its tests report that line; their
  cleanup now stops a replica still running with a signal, so that it prints them, and
  kills it after 5 s.
- `tools/testgate` prints report lines whether a test passes or not (the same change as
  #21's), so CI's log shows them for every test.
- A message gap also counts the time a test stopped a replica or cut its links on
  purpose (`TestRejoiningReplicaKeepsTheTerm` cuts one for 20 s, say), so only tick gaps,
  and message gaps of tests that stop or cut nothing, measure stalls.

### The stalls seen

All on GitHub Actions' runner, under the race detector:

| Where | What was recorded |
|---|---|
| #21's failure test, run 51401152202 | gaps of 200 to 680 ms between ticks on every replica through most of the run; once, 2.36 s on a replica just after it installed a snapshot (#21's late-tick lines) |
| #21's failure test, run 51563746642 | a follower's ticks 100 to 260 ms apart, and its leader stepped down (CheckQuorum); the case on #42 |
| This change's first commit, run 51601188464: every `internal/raftnode` test cluster and every `cmd/assignd` replica stopped by a signal (41 report lines) | the longest tick gap 201 ms (`cmd/assignd`'s `TestContendedHistoryIsLinearizable`), but for the two tests that stall a replica on purpose (`TestSlowSyncsStartNoElection`, 447 ms; `TestStallsAreRecorded`, 405 ms); message gaps of over 400 ms only in tests that stop, kill or cut off a replica |

The evidence folder keeps run 51601188464's log.

### The rule, and the timing

The rule: a follower's shortest wait, (ElectionTicks-2) times the tick, is at least
twice `worstStall`, the worst stall seen on CI. The twice is the margin of the rule
against slow syncs (`docs/notes/2026-12-24-the-election-timeout.md`), as a stall longer
than any seen yet may come. A leader's CheckQuorum window, ElectionTicks ticks, is longer
than that wait, so it is met too. `worstStall` is 680 ms; the choice is below.

| Test clusters | ElectionTicks | Tick, before → now | Shortest wait, before → now |
|---|---|---|---|
| `internal/raftnode`, tests not about elections | 50 | 10 ms → 30 ms | 480 ms → 1.44 s |
| `internal/raftnode`, tests about elections (`productionTimeout`) | 10 | 10 ms → 200 ms | 80 ms → 1.6 s |
| `cmd/assignd` test replicas | 50 | 20 ms → 30 ms | 960 ms → 1.44 s |

Production is unchanged: 10 ticks at `assignd`'s 100 ms tick. The tests about elections
keep its 10 ticks, so what they check (when an election timeout fires) is counted as in
production; only their tick is longer. `#21`'s two tests about elections in
`cmd/assignd` will need the same: 10 ticks at a 200 ms tick, when it merges main in.

The choice of `worstStall`:

- It is the longest gap between two ticks recorded on CI: 680 ms, on every replica of
  #21's failure test under the race detector (GitHub Actions run 51401152202, as its
  notes, `docs/notes/2026-12-23-what-a-replica-that-loses-its-leader-shows.md` on #21's
  branch, give it). CI's report lines from this change's own runs are in the table
  above; none was longer.
- The same run had one longer gap: 2.36 s between two ticks of a replica just after it
  installed a snapshot. I leave it out: a replica's loop is busy by design while it
  installs a snapshot (it writes and syncs the state), and that replica was a lagging
  follower, not the only one the leader could hear from. Were a test's quorum to hang on
  a replica installing a snapshot, this timing would not cover it; none does now, and
  #21's failure test is the one to watch.

### What it costs

The tests wait longer for elections: a cluster's first leader takes about 1.5 to 3 s at
the 30 ms tick (0.5 to 1 s before), and the tests about elections 2 to 4 s per election.
`TestRejoiningReplicaKeepsTheTerm` cuts a follower off for 100 ticks, five to ten
election timeouts, now 20 s. On my laptop (WSL 2, 16 CPUs, `-p 2`, the race detector),
the `internal/raftnode`, `cmd/assignd` and `tools/testgate` tests took 2 min 39 s, against
48 s before the timing changed, the AI tool's local runs.

Three tests change with the tick, keeping what they check:

- `TestSlowSyncsStartNoElection` slows the leader's syncs to 650 ms (220 ms before), so
  that 50 ticks still keep the leadership (twice 650 ms is under 1.44 s) and its planted
  fault, the production 10 ticks at the test tick (a longest wait of 570 ms), still
  loses it.
- `TestCutOffLeaderStepsDown`'s bound on how long a cut-off leader takes to give up is
  three election timeouts of its timing, 6 s. It was 3 s at a 100 ms timeout, thirty of
  them: in ticks the bound is now tighter, in seconds looser.
- `TestStallsAreRecorded` (new) slows one sync to 400 ms, under the 1.44 s.

### The tests and planted faults

- `TestAStalledFollowerKeepsTheLeader`: three replicas at the production 10 ticks and
  the 200 ms tick; one is stopped, so the leader hears from a quorum only through the
  other, whose syncs are slowed to 260 ms (the longest tick gap of the follower whose
  stall ended a leadership in #21's CI run 51563746642). Ten updates, the term and the
  leader checked after each. The planted fault old-election-timing (the tests about
  elections back at the 10 ms tick) fails it at the first update: the leader steps down.
- `TestTheTestTimingWithstandsTheWorstStall` checks the rule for both timings, and
  `TestTestReplicasRunAtFiftyTicks` for `cmd/assignd`'s.
- `TestStallsAreRecorded` and `TestStallsNeedTwoOfEach` check the recording; `TestStallsLine`
  and `TestThreeReplicas` check `assignd`'s line.
- My answer 3: `TestMessagesFollowTheLog` keeps 50 ticks but now forces three elections
  while its links lose messages (a MsgTimeoutNow to a follower, as #37's test does), and
  fails if the votes it checked came from fewer than four elections, one per term. The
  planted fault one-election (no election forced) fails it.

The planted faults, each run three times from a clean clone, are in the pull request's
description.

### Not shown

- What stalls the CI runner: a slow disk, or a runner that does not schedule the
  replicas' goroutines. The recording says how long, not why.
- That 680 ms is the worst CI can do: it is the worst seen in the runs recorded so far.
  The report lines of every later run add to them; a longer one means a new
  `worstStall` and new timing.
