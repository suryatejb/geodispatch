## 2026-12-24: the election timeout, a setting

An AI tool wrote this change and these notes, and I have not reviewed them. I chose the
approach (my answer 4 of 2026-12-24): the election timeout becomes a setting, the test
clusters use about 50 ticks for the tests that are not about elections, and the tests
about elections keep the production timeout.

### Why

The `internal/raftnode` tests failed on the CI runner with unplanned elections: a
leader change, or a term change, in tests that change neither (the evening entry of
2026-12-23 lists the runs). A scratch experiment that delayed one leader's file syncs
(`evidence/2026-12-23/slowsync-experiment-c185dd1-20261223T2249Z`) lost the leadership
at syncs of 100 ms or more: the test replicas' timeout was the production 10 ticks of a
10 ms test tick, so a follower waited only 100 to 190 ms. A leader sends nothing while
it syncs its log (every message waits for the sync of the Ready that holds it), so a
sync longer than a follower's wait starts an election.

### What changed

- `raftnode.Config.ElectionTicks`: the election timeout in ticks, etcd Raft's
  `ElectionTick`. It is needed, and at least 2 (more than the heartbeat's one tick);
  `Start` refuses anything else with `ErrBadConfig`. `DefaultElectionTicks` is 10, the
  value every replica had before.
- `assignd -election-ticks`, default `DefaultElectionTicks`. With the default tick of
  100 ms, a follower waits 1 to 2 s (1,000 to 1,900 ms) for a leader.
- The `internal/raftnode` test clusters use 50 ticks (`testElectionTicks`: a follower
  waits 500 to 990 ms at the 10 ms test tick). The two tests about elections,
  `TestCutOffLeaderStepsDown` (a cut-off leader steps down, CheckQuorum) and
  `TestRejoiningReplicaKeepsTheTerm` (a replica cut off for many timeouts does not raise
  the term, PreVote), keep the production 10 ticks (`productionTimeout`): what they
  check is when an election timeout fires. Every other test uses 50, including those
  that need a leader change: they wait for one, and an election takes longer now.
- `TestSlowSyncsStartNoElection`: once a leader is elected, its log syncs each take
  200 ms more, through 15 updates; no term or leader may change. The planted fault
  `short-timeout-slow-syncs` gives the same test the production 10 ticks, and it fails
  at its first update.
- `BenchmarkSaveSync` in `internal/raftnode/wal`: the time of a log write and sync (one
  `Save` of one 200-byte entry), with the median, 99th percentile and slowest in
  milliseconds, to measure the rule below on a machine.

### The rule

The election timeout's shortest wait, `ElectionTicks` times `Tick`, must be at least
twice the slowest log write and sync measured where the replicas run. The AI tool chose
the factor of two: one sync longer than the wait starts an election, and the margin is
for what the samples below can miss. Each sample is a line the replica logs (in #21's
code, not yet on main) for a sync longer than its tick, at most once a second, so a
slower sync between two lines is not ruled out.

Measured on the GitHub Actions runner, with the race detector, from the logs of #21's CI
runs (each line is a sample, not a distribution):

| Run | Saved in | Samples | Slowest |
|---|---|---|---|
| 51401152202 (the failure test, 20 ms tick) | `evidence/2026-12-23/ci-fail-logs-20261223T1853Z/run-51401152202-failed-log.txt` | 8, 30 to 167 ms | 167 ms, a lagging replica during a snapshot install |
| 51410154257 (the failure test, 20 ms tick) | `evidence/2026-12-23/ci-fail-logs-20261223T1853Z/run-51410154257-failed-log.txt` | 6, 22 to 49 ms | 49 ms |
| 51418447226 (f864da3: the raftnode tests at 10 ms and the failure test at 20 ms) | `evidence/2026-12-24/ci-21-f864da3-20261224T0008Z/log-failed.txt` | 97, 20 to 203 ms | 203 ms, replica 3 in the failure test under load |

The slowest is 203 ms, so the shortest wait must be at least 406 ms:

| Who | Timeout | Shortest wait | Against 406 ms |
|---|---|---|---|
| assignd, by default | 10 ticks of 100 ms | 1,000 ms | meets it, at about 4.9 times the slowest sync |
| raftnode tests not about elections | 50 ticks of 10 ms | 500 ms | meets it, at about 2.5 times |
| raftnode tests about elections | 10 ticks of 10 ms | 100 ms | does not: they can still see an unplanned election on a slow runner |
| cmd/assignd tests (unchanged) | 10 ticks of 20 ms | 200 ms | does not; they retry through a leader change (`retry`), and none has failed on one |

So the production default of 10 ticks stays: at assignd's 100 ms tick it meets the rule
with the slowest sync measured. That sync is the CI runner's with the race detector, a
slow case. My laptop's numbers come from `BenchmarkSaveSync`, run from main once this
merges, and are added to these notes then. The AWS disks are measured in Phase 3: the
timeout may need to change there (anticipated, not yet encountered).

### Not fixed

- The two tests about elections run at a 100 ms wait, under the rule. They can still
  fail on a runner whose sync takes longer than that. They are left at the production
  timeout, as I decided; the open problem is tracked as an issue.
- `cmd/assignd`'s tests start replicas with a 20 ms tick and the default 10 ticks. They
  are not changed here: they retry through leader changes, and #21's failure test,
  which is about failover, runs on the same helper.
- What made the leader change in #21's CI run of f864da3, whose syncs before the change
  were 29 to 31 ms (`evidence/2026-12-24/ci-21-f864da3-20261224T0008Z/README.md`), is
  not known. Its gaps between ticks (30 ms against a 10 ms tick) suggest a stalled
  process rather than a slow disk; that is inferred, not shown.
