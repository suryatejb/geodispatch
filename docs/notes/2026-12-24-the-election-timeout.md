## 2026-12-24: the election timeout, a setting

An AI tool wrote this change and these notes, and I have not reviewed them. I chose the
approach (my answer 4 of 2026-12-24): the election timeout becomes a setting, the test
clusters use about 50 ticks for the tests that are not about elections, and the tests
about elections keep the production timeout. The open problem is
[issue #42](https://github.com/suryatejb/geodispatch/issues/42).

Later: the test clusters' ticks changed, to withstand the worst stall seen on CI
([the test clusters' timing](2026-12-24-the-test-clusters-timing-and-the-stalls-on-ci.md)):
30 ms for the tests not about elections, 200 ms for those about elections, which keep
the 10 ticks. The times at the 10 ms test tick below are as they were before.
The same holds for the two `cmd/assignd` tests about elections that #21 added (the
failure test and `TestStepDownIsLogged`): when #21 took in that change, they moved to the
timing of `internal/raftnode`'s tests about elections, the production 10 ticks at
`electionTestTick` (250 ms now), so the table's row and the bullet under "Fixed since"
about them describe their 20 ms tick before
([the failure test's notes](2026-12-23-the-phase-1-failure-test.md)). The ticks have
changed again since: 40 ms for the tests not about elections, in both packages, and
250 ms for those about elections. The table below keeps each row's timing as it was when
it was written.

### Why

The `internal/raftnode` tests failed on the CI runner with unplanned elections: a
leader change, or a term change, in tests that change neither. The runs are listed under
"Open" in [where Phase 1 stands, evening](2026-12-23-where-phase-1-stands-evening.md).

A scratch experiment the AI tool ran on my laptop, never committed, delayed one leader's file syncs in
a 3-replica test cluster at the production timeout of 10 ticks of the 10 ms test tick
(`evidence/2026-12-23/slowsync-experiment-c185dd1-20261223T2249Z`: WSL 2, 4 of its 16 CPUs
(`taskset -c 6-9`), the race detector, 5 runs per delay). The term changed in 0 of 5
runs at 0, 20 and 50 ms, in 3 of 5 at 100 ms, and in 5 of 5 at 150 and 250 ms. A leader
sends nothing while it syncs its log (each message waits for the sync of the Ready that
holds it), so a sync longer than a follower's wait starts an election.

That the CI failures came from slow syncs is inferred, not shown. In the one raftnode
failure whose log has sync times (#21's run of f864da3), the syncs just before the term
changed took 29 to 31 ms, and the gaps between ticks were 30 ms against a 10 ms tick,
which suggests a stalled process more than a slow disk (inferred, not shown either).
A longer timeout covers any silence of the leader shorter than a follower's shortest
wait, a slow sync or a stalled process; it is not shown to be what fixes that failure.

### What changed

- `raftnode.Config.ElectionTicks`: the election timeout in ticks, etcd Raft's
  `ElectionTick`. It is needed, and at least 2 (more than the heartbeat's one tick:
  etcd Raft panics on less); `Start` refuses anything else with `ErrBadConfig`.
  `DefaultElectionTicks` is 10, the value every replica had before.
- `assignd -election-ticks`, default `DefaultElectionTicks`.
- How long a follower waits: etcd Raft draws a number of ticks from `ElectionTicks` to
  twice it less one, counted from the leader's last message. The first can come at
  once: the replica takes ticks and messages in one `select`, so a tick that fell due
  while it was busy (syncing, say) may be counted just after a message that came in
  meanwhile. So a follower waits from about (`ElectionTicks`-2) to (2 `ElectionTicks`-1)
  ticks, longer if its own ticks are late. At 10 ticks of assignd's default 100 ms
  tick, that is about 0.8 to 1.9 s. (The AI tool's review found the shorter wait by
  reading the code; no run has shown it.) A leader that hears from
  no majority steps down within one to two timeouts (CheckQuorum).
- The `internal/raftnode` test clusters use 50 ticks (`testElectionTicks`: a follower
  waits about 480 to 990 ms at the 10 ms test tick). The two tests about elections,
  `TestCutOffLeaderStepsDown` (a cut-off leader steps down, CheckQuorum) and
  `TestRejoiningReplicaKeepsTheTerm` (a replica cut off for many timeouts does not raise
  the term, PreVote), keep the production 10 ticks (`productionTimeout`), and each checks
  that it does: what they check is when an election timeout fires. Every other test uses
  50, those that need a leader change too: they wait for one, and it takes longer now.
  `TestMessagesFollowTheLog` checks that a replica grants votes only once they are
  durable; at 50 ticks it sees mostly the first election's votes, and it now fails if it
  sees none. Whether it should run at the production timeout instead is my call.
- The `cmd/assignd` tests start their replicas with 50 ticks of their 20 ms tick (a
  follower waits about 960 ms to 1.98 s), as answer 4 asks of every test cluster. A test about
  elections there gives `-election-ticks` again, and the last value wins: #21's failure
  test, which measures failover, is to keep the production 10 when it merges.
- `TestSlowSyncsStartNoElection`: once a leader is elected, each of its log syncs takes
  220 ms, a sleep in place of the sync, so that the time does not depend on the disk;
  through 15 updates, no replica's term or leader may change, checked after each update.
  The planted fault `short-timeout-slow-syncs` gives the same test the production 10
  ticks, under which a follower waits at most 190 ms here, and the test fails.
- `TestProductionTimeoutIsTheProductionDefault` pins `DefaultElectionTicks` to the 10
  these notes check, and `TestElectionTicksFlagDefault` checks assignd's default.
- `TestSlowSyncsStartNoElection` also fails if the 15 updates had fewer than 15 slowed
  syncs, or took less than 15 times 220 ms. It logs the slowed syncs per update (with
  `-v`); two are expected (the entry's `Save`, then the hard state's once it commits),
  each followed by the leader's messages. A failure says
  whether a replica has a new term, so the planted fault shows an election starting, not
  only a leader lost.
- The two tests about elections check each replica's own `Config`, and
  `TestTestReplicasRunAtFiftyTicks` checks that a `cmd/assignd` test replica says it runs
  at 50 ticks: assignd now prints its tick and `ElectionTicks` as it starts.
- `ElectionTicks` 0 is refused, not taken as the default as some other settings are: a
  branch that builds a `raftnode.Config` in Go and merges main must set it (#21, #29).
- The waits that assumed 10 ticks were checked: `leader()`, `settle()`, `waitFor()` and
  `propose()` wait 10 to 15 s, and `proposeRetrying()`'s 50-tick try is inside a 60 s
  loop, all far beyond a 50-tick election; `TestMinorityCannotCommit`'s 30-tick deadline
  (300 ms) for the cut-off leader's proposal now comes before the leader can step down
  (one to two timeouts, 500 ms or more), and the test asks only that the proposal fail,
  which it does either way; `TestRejoiningReplicaKeepsTheTerm`'s
  100-tick sleep stays at 10 ticks. In `cmd/assignd`, `retry` tries for 2 s at a time
  within 20 s, and each replica process has a one-minute limit; `TestThreeReplicas`
  holds two elections, each of about 0.96 to 1.98 s now, well inside both. #21's failure test,
  which already came close to the one-minute limit, would get 50 ticks if it merged
  without `-election-ticks 10`. No wait was changed.

### The rule

A follower's shortest wait, (`ElectionTicks`-2) times `Tick`, must be at least twice the
slowest log write and sync seen where the replicas run. The AI tool chose the factor of
two: one sync longer than the wait starts an election, and the margin is for what the
measurements and samples below can miss.

The measurement, from main: `BenchmarkSaveSync` and `BenchmarkSaveSyncMiB`
([a log sync benchmark](2026-12-24-a-log-sync-benchmark.md), #45), which time the log
save a replica makes for a Ready of one small entry and of about 1 MiB. The AI tool ran
them on my laptop on main's commit 23451aa, five runs of each (2,000 and 200 calls),
first with two CPUs idle and then with four busy loops on the same two CPUs
(`evidence/2026-12-24/syncbench-23451aa-20261224T0742Z`). The machine: a 13th-generation
Intel Core i7-13620H laptop, WSL 2 with 16 CPUs and 6,932 MiB of memory, the log on WSL's
ext4 virtual disk, on the laptop's NVMe SSD; the benchmark pinned to two CPUs, without
the race detector. Every call synced once.

| Ready | CPUs | Median, per run | Slowest, of all five runs |
|---|---|---|---|
| one 200-byte entry | idle | 0.64 to 0.72 ms | 12.10 ms |
| about 1 MiB | idle | 3.53 to 3.93 ms | 14.26 ms |
| one 200-byte entry | busy | 0.58 to 0.65 ms | 25.88 ms |
| about 1 MiB | busy | 9.5 to 10.6 ms | 44.87 ms |

The slowest on my laptop is 44.87 ms, so there the shortest wait must be at least
90 ms. The benchmark leaves out what its notes list, among them a Ready larger than
1 MiB, the largest entry, a snapshot and its compaction, a new segment's start, and a
disk shared by three replicas.

The CI runner is slower, and I have no benchmark run there: CI runs the benchmark only
as a test, for 20 calls, and does not keep its times. What I have from CI are samples: lines that #21's code (not yet on main) writes for a sync longer than
the tick, at most once a second for each kind of line, so a slower sync between two lines is not ruled out.
They come from three of #21's CI runs, in the "Tests (race detector)" job, on the
runner the CI workflow names (`runs-on: ubuntu-24.04`); the runner's size was not
recorded. A sample is one replica's line at one time; a line printed again in the same
log (the same replica, time and value) is counted once. A script the AI tool ran
extracted them from the saved CI logs; every line is in
`evidence/2026-12-24/ci-sync-samples-20261224T0618Z`. The extract records each line's
tick, not its test: a 20 ms tick is a `cmd/assignd` replica process, which every
`cmd/assignd` test starts, and a 10 ms tick is a raftnode test.

| Run | Ticks | Distinct samples | Range | Slowest |
|---|---|---|---|---|
| 51401152202 | 20 ms (cmd/assignd replicas) | 5 | 30 to 167 ms | 167 ms, replica 2 |
| 51410154257 | 20 ms (cmd/assignd replicas) | 5 | 22 to 49 ms | 49 ms, replica 1 |
| 51418447226 (f864da3) | 10 ms (raftnode tests, 3 lines) and 20 ms (cmd/assignd replicas, 94 lines) | 97 | 20 to 203 ms | 203 ms, replica 3, at the 20 ms tick |

The slowest seen on CI is 203 ms, so there the shortest wait must be at least 406 ms:

| Who | Timeout | Shortest wait | Against 90 ms (laptop) | Against 406 ms (CI) |
|---|---|---|---|---|
| assignd, by default | 10 ticks of 100 ms | about 800 ms | meets it, at about 18 times the slowest sync | meets it, at about 3.9 times |
| raftnode tests not about elections | 50 ticks of 10 ms | about 480 ms | meets it | meets it, at about 2.4 times |
| cmd/assignd tests not about elections | 50 ticks of 20 ms | about 960 ms | meets it | meets it, at about 4.7 times |
| raftnode tests about elections | 10 ticks of 10 ms | about 80 ms | does not (89.7 ms needed) | does not |
| cmd/assignd tests about elections (the failure test and `TestStepDownIsLogged`, from #21), until #21 took in the stall fix | 10 ticks of 20 ms | about 160 ms | meets it | does not |

So the production default of 10 ticks stays: at assignd's 100 ms tick it meets the rule
on my laptop by a wide margin, and against the slowest sync seen on the CI runner with
the race detector, a slow case. The disks the replicas get on AWS are measured with the
same benchmark when the replicas first run there, where the timeout may need to change
(anticipated, not yet encountered).

### Fixed since

- When this entry was written, the two tests about elections in `internal/raftnode` ran
  at about an 80 ms shortest wait, under the rule against both the laptop's slowest sync
  and CI's, so they could see an unplanned election on a disk or runner whose sync, or a
  stall, took longer than that. They were left at the production timeout, as I decided;
  issue #42 tracks it. Since the test clusters' new timing (above), they run at 10 ticks
  of 250 ms, a shortest wait of about 2 s.
- When #21 took in the stall fix: the two `cmd/assignd` tests about
  elections (the failure test and `TestStepDownIsLogged`, added by #21) ran at 10 ticks
  of their 20 ms tick, a shortest wait of about 160 ms, which met the rule against the
  laptop's slowest sync but not against CI's; two of the CI samples above, 167 and
  203 ms, came from these tests' own replicas. They now run at 10 ticks of 250 ms, a
  shortest wait of about 2 s, which meets it against both.

### Not fixed

- `ElectionTicks` has no upper bound: a mistyped large value would make a failover very
  slow. Whether to cap it is my decision to make.
