## 2026-12-24: the election timeout, a setting

An AI tool wrote this change and these notes, and I have not reviewed them. I chose the
approach (my answer 4 of 2026-12-24): the election timeout becomes a setting, the test
clusters use about 50 ticks for the tests that are not about elections, and the tests
about elections keep the production timeout. The open problem is
[issue #42](https://github.com/suryatejb/geodispatch/issues/42).

### Why

The `internal/raftnode` tests failed on the CI runner with unplanned elections: a
leader change, or a term change, in tests that change neither. The runs are listed under
"Open" in [where Phase 1 stands, evening](2026-12-23-where-phase-1-stands-evening.md).

A scratch experiment on my laptop, never committed, delayed one leader's file syncs in
a 3-replica test cluster at the production timeout of 10 ticks of the 10 ms test tick
(`evidence/2026-12-23/slowsync-experiment-c185dd1-20261223T2249Z`: WSL 2, 4 CPUs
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
  twice it less one, and the first tick after the leader's last message is partly gone,
  so a follower waits from (`ElectionTicks`-1) to (2 `ElectionTicks`-1) ticks. At 10
  ticks of assignd's default 100 ms tick, that is 0.9 to 1.9 s. A leader that hears from
  no majority steps down within one to two timeouts (CheckQuorum).
- The `internal/raftnode` test clusters use 50 ticks (`testElectionTicks`: a follower
  waits 490 to 990 ms at the 10 ms test tick). The two tests about elections,
  `TestCutOffLeaderStepsDown` (a cut-off leader steps down, CheckQuorum) and
  `TestRejoiningReplicaKeepsTheTerm` (a replica cut off for many timeouts does not raise
  the term, PreVote), keep the production 10 ticks (`productionTimeout`), and each checks
  that it does: what they check is when an election timeout fires. Every other test uses
  50, those that need a leader change too: they wait for one, and it takes longer now.
- The `cmd/assignd` tests start their replicas with 50 ticks of their 20 ms tick (a
  follower waits 980 ms to 1.98 s), as answer 4 asks of every test cluster. A test about
  elections there gives `-election-ticks` again, and the last value wins: #21's failure
  test, which measures failover, is to keep the production 10 when it merges.
- `TestSlowSyncsStartNoElection`: once a leader is elected, each of its log syncs takes
  220 ms, a sleep in place of the sync, so that the time does not depend on the disk;
  through 15 updates, no replica's term or leader may change, checked after each update.
  The planted fault `short-timeout-slow-syncs` gives the same test the production 10
  ticks, under which a follower waits at most 190 ms here, and the test fails.
- `TestProductionTimeoutIsTheProductionDefault` pins `DefaultElectionTicks` to the 10
  these notes check, and `TestElectionTicksFlagDefault` checks assignd's default.
- `BenchmarkSaveSync` in `internal/raftnode/wal`: the time of a log write and sync (one
  `Save` of one 200-byte entry), with the median, 99th percentile and slowest in
  milliseconds, to measure the rule below on a machine.
- The waits that assumed 10 ticks were checked: `leader()`, `settle()`, `waitFor()` and
  `propose()` wait 10 to 15 s, and `proposeRetrying()`'s 50-tick try is inside a 60 s
  loop, all far beyond a 50-tick election; `TestMinorityCannotCommit`'s 30-tick deadline
  (300 ms) for the cut-off leader's proposal now comes before the leader can step down
  (one to two timeouts, 500 ms or more), and the test asks only that the proposal fail,
  which it does either way; `TestRejoiningReplicaKeepsTheTerm`'s
  100-tick sleep stays at 10 ticks. No wait was changed.

### The rule

A follower's shortest wait, (`ElectionTicks`-1) times `Tick`, must be at least twice the
slowest log write and sync seen where the replicas run. The AI tool chose the factor of
two: one sync longer than the wait starts an election, and the margin is for what the
samples below can miss.

The samples are not a measurement from main. They are lines that #21's code (not yet on
main) writes for a sync longer than the tick, at most once a second, so a slower sync
between two lines is not ruled out. They come from three of #21's CI runs, each on a
GitHub-hosted `ubuntu-24.04` runner, in the "Tests (race detector)" job; the runner's
size was not recorded. A sample is one replica's line at one time; a line printed again
in the same log (the same replica, time and value) is counted once. Every line is in
`evidence/2026-12-24/ci-sync-samples-20261224T0618Z`.

| Run | Ticks | Distinct samples | Range | Slowest |
|---|---|---|---|---|
| 51401152202 | 20 ms (the failure test) | 5 | 30 to 167 ms | 167 ms, replica 2 |
| 51410154257 | 20 ms (the failure test) | 5 | 22 to 49 ms | 49 ms, replica 1 |
| 51418447226 (f864da3) | 10 ms (raftnode tests, 3 lines) and 20 ms (the failure test) | 97 | 20 to 203 ms | 203 ms, replica 3, in `TestFailureLeaderKilledUnderLoad` |

The slowest is 203 ms, so the shortest wait must be at least 406 ms:

| Who | Timeout | Shortest wait | Against 406 ms |
|---|---|---|---|
| assignd, by default | 10 ticks of 100 ms | 900 ms | meets it, at about 4.4 times the slowest sync |
| raftnode tests not about elections | 50 ticks of 10 ms | 490 ms | meets it, at about 2.4 times |
| cmd/assignd tests | 50 ticks of 20 ms | 980 ms | meets it, at about 4.8 times |
| raftnode tests about elections | 10 ticks of 10 ms | 90 ms | does not: they can still see an unplanned election on a slow runner |

So the production default of 10 ticks stays: at assignd's 100 ms tick it meets the rule
against the slowest sync seen, on the CI runner with the race detector, a slow case.
Measured from main, my laptop's numbers come from `BenchmarkSaveSync` once this merges,
and are added to these notes then; the AWS disks are measured in Phase 3, where the
timeout may need to change (anticipated, not yet encountered).

### Not fixed

- The two tests about elections run at a 90 ms shortest wait, under the rule. They can
  still fail on a runner whose sync, or a stall, takes longer. They are left at the
  production timeout, as I decided; issue #42 tracks it.
- `ElectionTicks` has no upper bound: a mistyped large value would make a failover very
  slow. Whether to cap it is my decision to make.
