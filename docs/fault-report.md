# Fault report

An AI tool wrote this report from the saved notes of each check, and I have not reviewed
it. It covers what is on `main`: the faults injected, the histories and models checked,
the bugs found, and what none of it proves. Every check and number comes from the notes
named beside it, which say how each was run. Nothing here ran on AWS: every replica ran
as a local process or in a test process on one machine, over 127.0.0.1.

## Phase 1: one Raft group of the assignment tier

**Status (2027-01-01):** Phase 1 is not done. The outline's failure test, which kills
the leader under load and checks the history, is on `main` (#21). So is the failover
measured with it at production's timing ([results](results.md#leader-failover)). This
report covers faults and checks; Phase 1's other measurements (commit latency,
assignments/s, snapshot time) and where they stand are in the
[results](results.md#phase-1-one-replicated-assignment-shard-in-progress).

### Faults injected

| Fault | How | Where it is used |
|---|---|---|
| Messages lost, delayed, cut off between two replicas, partitions, one replica isolated | A transport that wraps the real one (`Faults` in `internal/raftnode/transport.go`), with a seed for its random choices | The replica tests in `internal/raftnode` ([notes](notes/2026-12-22-the-raft-node-part-3-the-replica-s-loop-and-a-transport-with-faults.md)), for example `TestReplicasAgreeOverABadNetwork` (20% of messages lost, random delays), `TestMinorityCannotCommit`, `TestCutOffLeaderStepsDown`, `TestRejoiningReplicaKeepsTheTerm` |
| A replica process killed (SIGKILL) and restarted | Each of three `assignd` processes in turn, during a contended run | `TestContendedHistoryIsLinearizable` ([notes](notes/2026-12-23-the-porcupine-check.md), [and](notes/2027-01-01-the-linearizability-run-waits-out-each-election.md)) |
| The leader killed (SIGKILL) under load, after a follower that was stopped has caught up from a snapshot | Three `assignd` processes with four clients; a follower stopped until the leader has compacted its log past it, restarted, then the leader killed with all three running | `TestFailureLeaderKilledUnderLoad` ([notes](notes/2026-12-23-the-phase-1-failure-test.md)); ten runs of it at production's timing by `bench/failover.sh` ([notes](notes/2027-01-01-the-failover-measured-at-productions-timing.md)) |
| A real replica's log sync fails, so its state on disk is unknown | A build with `-tags faultinject` and `-fault-fail-sync-after` | `TestFaultInjectionUnsafeLogExitsThroughTheMarker` in `cmd/assignd`: the replica writes its boot-ID marker and exits, and refuses to start again in the same boot |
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
vehicles and six riders competing for about 19 s (since #59), each replica killed and
restarted in turn. Every try of every call is recorded with its start, end and result.
The run fails unless the history is linearizable under a model of one vehicle (its
version, status, fencing token and the keys that succeeded on it), and unless the run
really had contention, a replica that could not be reached, a change of leader or term
seen by a client, a retry answered as a retry, and a stale complete refused.

Known-bad inputs, each shown to fail:
- the planted bug the outline names, an assign that skips the version check
  (`version-check-skipped`, in a throwaway copy): Porcupine answers Illegal;
- twelve hand-built illegal histories in `check/linear`'s tests, one for each rule.

**The failure test's history** (`TestFailureLeaderKilledUnderLoad`, checked by
`check/history`, [notes](notes/2026-12-23-the-phase-1-failure-test.md)): every try of
every call is recorded. After the run, every acknowledged assign is sent again, exactly
as it was, to the replica that caught up from a snapshot, and to no other. It must come
back as a retry of the same assignment, with the same fencing token, and the assignment
must still exist; every acknowledged complete must still be completed. The check also
fails the run if the replica killed was not the leader, if an election had begun before
the kill, if nothing was in flight at the kill, if the follower caught up without a
snapshot, if any call was refused, or if any client never wrote again after the kill.

Known-bad inputs, each shown to fail:
- three real runs that must fail, each with exactly its own problems: the kill hits a
  follower; the follower catches up from the log (no snapshot); the kill comes when
  nothing is in flight;
- unit tests in `check/history`: a good run, and a known-bad run for each check;
- planted faults in throwaway copies, on the commit that merged (#21): 49 of 49 caught,
  each in 3 of 3 runs, and 35 of 35 in the test's diagnostics
  ([block 18's notes](notes/2027-01-01-block-18-the-approved-targets-and-the-phase-1-pull-requests.md)).

Ten runs of the good case at production's timing (a 100 ms tick, 10 election ticks)
passed every check. The group was writable again between 1.31 and 1.88 s after the kill
([results](results.md#leader-failover)).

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
| Unplanned elections in the `internal/raftnode` tests on CI (issue #42): a replica's stalls there were longer than the test clusters' election timeout allowed | CI runs, then the gaps between ticks and between messages recorded on CI | #49: the test clusters' timing is set from the stalls seen on CI ([notes](notes/2026-12-24-the-test-clusters-timing-and-the-stalls-on-ci.md)). #42 stays open for the cases recorded there |
| A replica's loop neither ticks nor answers messages while it installs a snapshot: on CI, a follower catching up this way stalled for up to 2.36 s | The failure test's replica logs on CI's race job | Open: #52. The test clusters' timing leaves these stalls out, by my decision, so that the cause gets fixed |
| The linearizability run sometimes saw no failover: each kill's wait was shorter than the test replicas' new election timeout, and clients that failed together moved to the same replica | Found while `main` was merged into #21, then reproduced on my laptop under `-race` ([notes](notes/2027-01-01-the-linearizability-run-waits-out-each-election.md)) | #59: the load stays on after each kill for the longest election timeout plus twice CI's worst stall, and clients move to a random replica after a random pause |
| A take test could not reach the bound it checks (the largest take held 185 where 256 were needed): the first take, made before the sync was held, could take so many proposals that fewer than 256 were left to wait | CI, in the step with batching off, then on one CPU under `-race` ([notes](notes/2027-01-01-the-take-tests-wait-for-every-proposal.md)) | #80: the test proposes one command, waits until the sync is held, then proposes the rest |
| A timed-out end-to-end run went on: GNU timeout's signal to the script's whole process group also killed its watchdog, and the script's cleanup then hung waiting for it | CI, once, then 978 runs with the signal at a range of delays on my laptop (17 hung) ([notes](notes/2027-01-01-the-end-to-end-scripts-watchdog-and-a-group-signal.md)) | #67 ([lessons](lessons-learned.md#a-signal-to-the-whole-group-stopped-the-watchdog-too)) |

### What it does not prove

- **One kill per failure-test run, on one machine.** Each run kills one leader, once,
  with all three replicas up; it shows nothing about a second failure during the
  failover, a partition, or a snapshot install under way when the leader dies (the runs
  kill it only after the install). The failover's longest run, 1.88 s against the 2 s
  target, was over 127.0.0.1: latency between availability zones will add to it, and
  Phase 8 measures it again there
  ([#86](https://github.com/suryatejb/geodispatch/issues/86)). The Porcupine run's
  kills change the leader or the term, but a restarted follower can start an election
  too, so that run shows a change, not that killing the leader caused it.
- **Batching inferred, not recorded.** The ten failover runs do not record whether the
  replicas ran batched. The failure test's own check makes that follow from a passing run
  for every replica whose check ran, which is not known for the replica that was never
  killed or restarted, as it never reports ([#81](https://github.com/suryatejb/geodispatch/issues/81)).
- **Local only.** Every replica ran on one machine. The faulty transport stands in for
  a network inside a test process; the `assignd` runs use gRPC over 127.0.0.1. Nothing
  here measures a real network, clock drift, or a disk that lies about a sync.
- **Small models.** Porcupine checks one vehicle at a time over a run of about 19 s, with
  leases, offline vehicles, renew and assignment IDs left out. TLC checks bounded
  configurations.
- **One group, no gateway.** The two TLC findings about keys across groups are rules
  for Phase 2's gateway, which does not exist yet.
- **The same author.** An AI tool wrote the code, the tests, the model and the
  Porcupine model; the Porcupine notes say its model was written from the outline, not
  from `internal/assign`, but by the same tool, so it is not an independent reading.
