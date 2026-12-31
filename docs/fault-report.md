# Fault report

An AI tool wrote this report from the saved notes of each check, and I have not reviewed
it. It covers what is on `main`: the faults injected, the histories and models checked,
the bugs found, and what none of it proves. Every check and number comes from the notes
named beside it, which say how each was run. Nothing here ran on AWS: every replica ran
as a local process or in a test process on one machine, over 127.0.0.1.

## Phase 1: one Raft group of the assignment tier

**Status (2026-12-31):** Phase 1 is not done. The failure test of the outline, which
kills the leader under load and checks the history, is in an open pull request (#21),
so nothing below shows a failover under load. Neither do the Phase 1 measurements, whose
scripts are in another open pull request (#47).

### Faults injected

| Fault | How | Where it is used |
|---|---|---|
| Messages lost, delayed, cut off between two replicas, partitions, one replica isolated | A transport that wraps the real one (`Faults` in `internal/raftnode/transport.go`), with a seed for its random choices | The replica tests in `internal/raftnode` ([notes](notes/2026-12-22-the-raft-node-part-3-the-replica-s-loop-and-a-transport-with-faults.md)), for example `TestReplicasAgreeOverABadNetwork` (20% of messages lost, random delays), `TestMinorityCannotCommit`, `TestCutOffLeaderStepsDown`, `TestRejoiningReplicaKeepsTheTerm` |
| A replica process killed (SIGKILL) and restarted | Each of three `assignd` processes in turn, during a contended run | `TestContendedHistoryIsLinearizable` ([notes](notes/2026-12-23-the-porcupine-check.md)) |
| Replicas restarted at random with messages dropped | 12 seeds | `TestReplicasRestartFromTheirLogs` |
| A power cut: writes not yet synced are lost | A test disk that keeps only what was synced | `TestAcknowledgedCommandsSurviveAPowerCut`, `TestPowerCutDuringTakeSnapshot`, `TestPowerCutDuringASnapshotInstall`, and the write-ahead log's crash tests ([lessons](lessons-learned.md#the-test-disk-forgot-too-much)) |
| A sync that fails; a damaged or too-short entry; a damaged log or snapshot | Errors from the test disk; hand-built bad records | `TestFailedSyncStopsTheReplica`, `TestBadEntryStopsTheReplicas`, `TestBadSnapshotIsRefused`, and one error for each of the log's rules ([notes](notes/2026-12-22-the-log-one-error-for-each-rule.md)) |
| A follower far behind the leader's compacted log | The follower stopped while 100 updates commit without it, until the leader's log no longer holds what it lacks | `TestLaggingReplicaCatchesUpFromASnapshot`, `TestAProposalCoveredByASnapshotIsAnswered` |

**Seeds.** The transport's choices and the restarts come from a seed, but the same seed
does not repeat a run exactly: etcd Raft draws its election timeouts from its own random
source, which a test can't seed (a comment in `internal/raftnode/storage_test.go` says
so), and the goroutines' timing differs between runs. A seed that replays a whole run
step by step is Phase 4's deterministic simulation.

### Histories checked

**Linearizability, with Porcupine** (`TestContendedHistoryIsLinearizable`,
[notes](notes/2026-12-23-the-porcupine-check.md)): three `assignd` processes, two
vehicles and six riders competing for about 9 s, each replica killed and restarted in
turn. Every try of every call is recorded with its start, end and result. The run fails
unless the history is linearizable under a model of one vehicle (its version, status,
fencing token and the keys that succeeded on it), and unless the run really had
contention, a replica that could not be reached, a change of leader or term seen by a
client, a retry answered as a retry, and a stale complete refused.

Known-bad inputs, each shown to fail:
- the planted bug the outline names, an assign that skips the version check
  (`version-check-skipped`, in a throwaway copy): Porcupine answers Illegal;
- twelve hand-built illegal histories in `check/linear`'s tests, one for each rule.

### Models checked

**The assign protocol in TLA+, checked with TLC** (`spec/Assign.tla`,
[notes](notes/2026-12-23-the-tla-model-of-the-assign-protocol.md)): riders and Raft
groups over a network that loses, duplicates, reorders and delays without bound. The CI
job `spec` runs every configuration. In the notes' table:
- six configurations of the protocol as built and three of its settling step, from 1,731
  to 2,249,481 distinct states, finish with no error;
- the planted flaw the outline names, no version check (`AssignNoVersionCheck.cfg`),
  violates `NoOrphan`;
- every invariant has a planted fault that trips it.

TLC checks small, bounded configurations completely; it says nothing about larger ones.
One larger configuration (two riders, whole rides, the settling step) did not finish in
10 minutes: 10,057,395 distinct states with no violation, 2,009,485 still queued.

### Bugs found

None of these came from a seed. TLC's findings are reproduced by their configuration,
as TLC checks it completely; the fuzz finding by the input kept in the repository; the
others by tests that do not replay a run exactly.

| Bug | Found by | Fixed |
|---|---|---|
| Idempotency keys are kept per group, so a rider that tries a second group with the same key while its first try is open can get two vehicles for one ride | TLC, `AssignTwoGroupsNoWait.cfg` (a reviewer saw that the first model's single key memory hid it) | A Phase 2 rule for the gateway (`CrossGroupWait` in the model); not built yet |
| A rider that gives up while an earlier try is open can leave a vehicle held until its lease ends | TLC, `AssignEagerGiveUp.cfg` | A Phase 2 rule: give up only when every try was refused |
| A late try of a ride request, after its key was forgotten, could assign a vehicle to a rider who had moved on | TLC, before forgetting dropped the key's requests | In the model's rules for forgetting a key |
| A write waiting on a follower that installs a snapshot was never answered | The failure test (#21) on CI's race job, then on my laptop under `-race` on 2 CPUs ([notes](notes/2026-12-23-a-write-waiting-on-a-replica-that-installs-a-snapshot.md)) | #28: such proposals get `ErrCoveredBySnapshot` and are sent again |
| A complete command whose unused vehicle ID was invalid UTF-8 was applied, but the log would hold another command; the encoder's half would have stopped every replica that read it | `FuzzApply`, then an automated review ([lessons](lessons-learned.md#a-field-a-command-does-not-use-was-never-checked)); the failing input is kept in `internal/assign/testdata/fuzz` | Merged: each kind of command carries only its own fields, and the encoder refuses invalid UTF-8 |
| The test disk forgot too much, and then too little, so the log's crash tests passed with planted faults | Planted faults and an automated review ([lessons](lessons-learned.md#the-test-disk-forgot-too-much), [and](lessons-learned.md#the-test-disk-also-forgot-too-little)) | Merged |
| Unplanned elections in the `internal/raftnode` tests on CI (issue #42): a replica's stalls there were longer than the test clusters' election timeout allowed | CI runs, then the gaps between ticks and between messages recorded on CI | Open: #49 |

### What it does not prove

- **No failover under load yet.** The outline's failure test is not on `main`. The
  Porcupine run's kills change the leader or the term, but a restarted follower can
  start an election too, so the run shows a change, not that killing the leader caused
  it.
- **Local only.** Every replica ran on one machine. The faulty transport stands in for
  a network inside a test process; the `assignd` runs use gRPC over 127.0.0.1. Nothing
  here measures a real network, clock drift, or a disk that lies about a sync.
- **Small models.** Porcupine checks one vehicle at a time over a run of about 9 s, with
  leases, offline vehicles, renew and assignment IDs left out. TLC checks bounded
  configurations.
- **One group, no gateway.** The two TLC findings about keys across groups are rules
  for Phase 2's gateway, which does not exist yet.
- **The same author.** An AI tool wrote the code, the tests, the model and the
  Porcupine model; the Porcupine notes say its model was written from the outline, not
  from `internal/assign`, but by the same tool, so it is not an independent reading.
