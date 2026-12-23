## 2026-12-22: the Raft node, part 3: the replica's loop, and a transport with faults

The third part of the Raft node runs a replica: Raft's loop, the state machine, and
proposals with their results. It also adds an in-process network and a transport that
loses, delays and cuts off messages, for the tests now and the failure test later. An
AI tool wrote it (`internal/raftnode/node.go`, `transport.go`), and I have not reviewed
it.

### How it works

- `Start(cfg)` checks the configuration (the replica is one of `Peers`, no peer is 0
  or given twice, the log and state directories are absolute and neither is inside the
  other; `ErrBadConfig` otherwise). A new replica then compares its timing rules with
  any recorded (`ErrOtherRules`), opens its log (creating it only if no rules are
  recorded; `ErrNotNew` if it holds state), and only then records its rules. Recorded rules therefore mean the log was
  made before them, so a new start that finds rules but no log is a replica whose log
  is lost: it gets `ErrNoLog`, as a start that is not new does, and must be replaced.
  A replica that has lost its log and its rules file both (one volume replaced, say)
  can't tell that it ran before: only the operator keeps it from being started as new
  under its old ID.
  A replica that is not new opens its log (so a lost log gets `ErrNoLog`) and then
  checks its rules. A new replica bootstraps the group from `Peers`.
- One goroutine owns Raft and the state machine. Each Ready is handled in this order:
  it is made durable (`Persist`), then its messages are sent, then its committed
  entries are applied, then the waiting proposals end if the leader or the term
  changed, then Raft is told (`Advance`).
- Every replica applies the command decoded from the committed entry, the proposer
  included, never the one it holds in memory. An entry that does not decode, or that
  the state machine refuses for its position, stops the replica (`ErrBadEntry`): it
  must not skip an entry the others apply.
- Any error from the log stops the replica, and `Err()` says why. For `wal.ErrUnsafe`
  the process must then exit through the boot-ID marker; that is `cmd/assignd`'s part.
- `Propose(ctx, cmd)` dates the command with the replica's clock, proposes it, and waits
  for the result of applying it here. A follower's proposal goes to the leader. The
  wait ends with the result, with ctx, after `ProposeTimeout` (10 s) if ctx has no
  deadline, or with `ErrOutcomeUnknown` when the leader or the term changes. In those
  last three cases the command may still be applied later, or never: the caller
  retries with the same idempotency key, and gets the first result if there was one.
  While there is no leader, Raft refuses it (`ErrDropped`), and nothing was proposed.
- A Ready that carries a snapshot stops the replica with `ErrSnapshot`, before the
  snapshot is made durable. Installing snapshots comes with snapshots themselves.
- The leader proposes an Expire command every `ExpireEvery`, so leases end on time.
- `MemNet` delivers messages between replicas in one process; `Faults` wraps any
  transport and loses messages at a rate, delays them by a random time (so they arrive
  out of order), cuts links between groups of replicas, both ways, and cuts one link in
  one direction (`Cut`).

### Decisions the AI tool made, for me to confirm

- **The state machine's index counts commands, not Raft entries.** The state machine
  needs consecutive indices, and Raft's log also holds a new leader's empty entry and
  configuration changes. Every replica skips the same entries, so the count is the
  same everywhere. Snapshots (a later part) must store it with the Raft index.
- **A proposal's entry carries the proposer's ID, a random number drawn at each start,
  and a sequence number**, before the encoded command. The proposer answers a waiting
  caller only from an entry with all three; without the random number, an entry
  replayed after a restart could answer a new proposal with an old result.
- **The timing rules are recorded at creation** (`assign-rules.json` in the state
  directory, written synced), and a replica started with other rules is refused
  (`ErrOtherRules`): replaying the log with another lease would make it diverge.
- **A proposal over the log's entry limit is refused** before it reaches Raft
  (`ErrTooBig`), since the log would refuse it at every restart.
- **Proposals whose callers stopped waiting are dropped** from the waiting list on the
  Expire cadence, so the list does not grow.
- **Raft's settings:** a tick of `Tick`, elections after 10 ticks, a heartbeat each
  tick, `CheckQuorum` and `PreVote` on (a leader cut off from the majority steps down,
  and a replica that rejoins does not disrupt the term).
- **A proposal waits at most `ProposeTimeout`, 10 s by default,** when its caller gave
  no deadline. A follower's forwarded proposal that is lost is never sent again, and
  without a bound the caller would wait for ever.
- **A change of leader or term ends every waiting proposal with `ErrOutcomeUnknown`**,
  after the Ready's committed commands have answered theirs. Some of them may still
  commit under the new leader; the caller's retry with the same key finds out.
- **A snapshot is refused (`ErrSnapshot`) until this code can install one**, rather
  than saved and ignored, which would let the replica apply later commands to a state
  machine without the snapshot's state.
- **The upgrade rule for the timing rules:** the file must hold exactly the JSON the
  replica's rules encode to, byte for byte. A later version that adds a field to the
  rules must handle an older file explicitly; until then any difference refuses the
  start.

### How it is checked

Three replicas in one process, on real logs in temporary directories, with a tick of
10 ms. Each test stops every replica it started.

- `TestReplicasAgree`: 40 updates through all three replicas, followers included; the
  state machines are byte for byte the same at the end, and pass their own check.
- `TestReplicasAgreeOverABadNetwork`: 30 updates with 20% of messages lost and delays
  of up to 30 ms, retried when their outcome is unknown; all applied, the same
  everywhere.
- `TestAcknowledgedResultsSurviveLeaderLoss`: the leader is stopped after 10
  acknowledged updates; 10 more go through the new leader; the old one restarts from
  its log, catches up, and every acknowledged update is on every replica.
- `TestRestartedReplicaCatchesUp`: a follower misses 15 updates and catches up.
- `TestMinorityCannotCommit`: a leader cut off from the others can't get a proposal
  acknowledged, the majority goes on, and after the network heals the cut-off command
  is applied nowhere.
- `TestMessagesFollowTheLog`: a transport checks, as each message leaves, that the
  sender's log already holds the entries it acknowledges and the vote it grants.
- `TestBadEntryStopsTheReplicas`: an entry shorter than the envelope, and one that is
  not a command, stop every replica after the commands before them.
- `TestFailedSyncStopsTheReplica`: a follower whose syncs fail stops, says why, and
  refuses proposals; the other two go on.
- `TestStartRefusals`: other timing rules, a start as new again, a lost log (absent,
  or an empty directory, as new and not), a rules file missing from a replica that is
  not new, a second start and a second copy while the replica runs, and eight bad
  configurations (not a peer, a peer twice, peer 0, relative directories, one
  directory inside the other, the same directory). Each refused new start leaves the
  log's files as they were.
- `TestAcknowledgedCommandsSurviveAPowerCut`: three callers propose updates; after 60
  are acknowledged, the power goes off on all three replicas at once, just after a
  write and before its sync. Each file then loses what was written after its last
  sync, and a file whose directory entry was never synced disappears. All three restart
  from their logs, and every acknowledged update is on every replica. The test fails if
  the cut lost no bytes. (The file system model counts renames, removals and
  truncations as durable at once, and keeps directories; it is in `power_test.go`.)
- `TestCutOffLeaderStepsDown`: a leader cut off from the others steps down, and the
  proposal waiting on it (with a 10 s deadline) gets `ErrOutcomeUnknown` within 3 s.
  Retried through the new leader, it is applied; a first retry that finds it applied
  already (`STALE_SEQ`) fails the test.
- `TestCutShortNewStartCanBeRedone`: a new replica's first start, cut short after its
  log is created and closed but before Raft's first state reaches it, with or without
  its rules recorded, starts again as new and leads; a new start refused for other
  rules leaves no log behind. A crash inside the log's creation is the log's own
  tests' concern.
- `TestRejoiningReplicaKeepsTheTerm`: a follower cut off for 1 s (five to ten election
  timeouts) comes back without changing the term or the leader.
- `TestProposeTimeoutBoundsAWait`: a follower's proposal with no deadline, forwarded
  over a link that loses it, ends with the deadline after `ProposeTimeout`.
- `TestSnapshotIsRefused`: a snapshot sent to a follower stops it with `ErrSnapshot`,
  and the snapshot is not in its log.
- `TestExpireEndsLeases`: an assignment not renewed is expired on every replica.
- `TestAbandonedProposalsAreForgotten`: a follower's proposals, lost on the way to the
  leader and abandoned by their callers, are dropped by the next sweep while the leader
  stays the same.
- `TestOldEntryAnswersNoNewProposal`, `TestTooBigIsRefused`, `TestFaults`: the rules
  above, one by one.
- Every acknowledged update's result must be about the vehicle it updated, in the
  cluster helpers and in the power-cut test.

The package passes three runs in a row with the race detector (37 s on 1f9b9b7; the
test command, building included, peaked at 234 MB).

### Planted faults

32 faults, each planted alone in a clean clone of 1f9b9b7, with the test named for
it run three times: 32 of 32 caught. Two of them crash the test binary through etcd
Raft's own panic rather than fail an assertion: ignoring an error from `Persist`
("tocommit(6) is out of range"), and installing a snapshot instead of refusing it
("need non-empty snapshot"). The evidence and the list are in
`evidence/2026-12-22/proofs-node9`.

| Fault | Test that catches it |
|---|---|
| messages sent before `Persist` | `TestMessagesFollowTheLog` |
| an error from `Persist` ignored | `TestFailedSyncStopsTheReplica` (by Raft's panic) |
| an entry that doesn't decode, or is too short, skipped | `TestBadEntryStopsTheReplicas` |
| Raft's index given to the state machine | `TestReplicasAgree` |
| the start's random number not checked | `TestOldEntryAnswersNoNewProposal` |
| other rules, a missing rules file, a bad configuration (4 faults) accepted | `TestStartRefusals` |
| no Expire commands | `TestExpireEndsLeases` |
| abandoned proposals kept | `TestAbandonedProposalsAreForgotten` |
| an entry over the limit accepted | `TestTooBigIsRefused` |
| bootstrap on a restart | `TestAcknowledgedResultsSurviveLeaderLoss` |
| `Faults` ignoring cuts, losses or delays (4 faults) | `TestFaults`, `TestMinorityCannotCommit` |
| `Isolate` keeping links; no `ErrOutcomeUnknown`; `CheckQuorum` off | `TestCutOffLeaderStepsDown` |
| a snapshot installed | `TestSnapshotIsRefused` (by Raft's panic) |
| `PreVote` off | `TestRejoiningReplicaKeepsTheTerm` |
| no default deadline | `TestProposeTimeoutBoundsAWait` |
| the log's sync removed | `TestAcknowledgedCommandsSurviveAPowerCut` |
| rules written before the log; rules not compared before it | `TestStartRefusals`, `TestCutShortNewStartCanBeRedone` |
| a new start with rules recorded allowed to create a log | `TestStartRefusals` |
| the log's lock ignored; the advice to replace given on any error | `TestStartRefusals` |

The first full run (on ffbea8a) caught 22 of 27. Its misses showed that the
bad-configuration cases were refused for other reasons (hence `ErrBadConfig`), and
that the runner ran the no-fsync fault in the log's package instead of the node's. A
later run showed that, with the directory checks removed, the relative-directory
cases reached the source tree; the log refused it without writing, and the test now
runs in its own directory. No check here is untested by a planted fault except the
directory syncs of `mkdirSynced` (not observable on a real file system) and the
result that wins over a deadline in `send` (a race no test forces).

### After the first review

An independent review of the first version found no blocker and five things to fix.
All five are fixed:

1. A snapshot in a Ready was made durable but not installed, so the replica would have
   gone on without its state. It now stops with `ErrSnapshot` first.
2. A proposal could wait for ever: a lost forwarded proposal is not sent again, and the
   transport's comment wrongly said Raft resends everything. Proposals now have a
   default deadline and end when the leader or the term changes, and the comment says
   what Raft does and doesn't resend.
3. The leader-loss test passed even with syncing turned off, since stopping a replica
   loses nothing. The power-cut test now fails when the log does not sync.
4. No test covered a missing rules file on a replica that is not new, and the state
   directory's parent was not synced after it was made. Both are fixed; the directory
   sync itself is not observable in a test on a real file system, and no test covers
   it.
5. No planted faults were listed, and turning `CheckQuorum` or `PreVote` off failed no
   test. The step-down and rejoin tests now catch both; the planted faults are below.

The smaller points, answered:

- `Start` did not check `ID` against `Peers`, duplicates, or the directories; it now
  does.
- Messages Raft refuses in `Step` are dropped without being counted. A metric for them
  comes with the service's metrics.
- A Raft invariant that breaks (`Panicf`) crashes the process. That is what I want: the
  process exits non-zero, and the replica restarts from its log.
- When a result arrives as the caller's deadline ends or the replica stops, the result
  now wins. No test forces that race.
- `Delay` with an impossible range panicked inside the random draw; it now panics at
  once with a message saying why.
- Results were checked only by their code; they are now also checked by vehicle.

### After the second review

A second independent review, of the fixed version, found no blocker and three things
to fix:

1. The bad-configuration cases in `TestStartRefusals` passed with the checks removed:
   a missing log or rules file refused them anyway. Start's checks now return
   `ErrBadConfig`, and the test asserts it (this was also found by the planted faults,
   and fixed before the review's answer).
2. The review said a new replica's first start, cut short between creating its log and
   recording its rules, could not be started again without wiping it by hand, and
   that a new start refused for other rules left a log behind. I changed the order so
   that a new replica recorded its rules first. The third review showed that this was
   wrong twice over: a log that holds nothing yet already counts as new, so the cut
   start could be redone all along; and recording the rules first let a refused new
   start write rules for a replica that is not new. The order is now the one under
   "How it works", and the third review's section says what each test shows.
3. The power-cut file system might let writes bypass the switch through methods it
   does not override. It does not: `wal.File` has only `Write`, `Sync` and `Close`, and
   of `wal.FS`'s methods the ones it does not override are reads, `MkdirAll` (whose
   directories the model keeps, as it says) and `Lock`.

The smaller points:

- `TestFaults` read the delivered messages while a timer could write them; it now
  holds a lock.
- The comments said Raft sends lost votes again; a lost vote is replaced by a new
  election. Both comments now say what is and is not made up for.
- The notes said a retried command "is applied once", which the test does not show;
  they now say what it does show.
- The power-cut test's callers stopped at any error, so a leader change before the
  cut could end every caller and fail the test for the wrong reason. They now go on
  until the power is off, and check each result's vehicle.
- Abandoned proposals are swept on the Expire cadence: with a long `ExpireEvery` they
  wait that long. In this service it is about a second, and `ProposeTimeout` bounds
  each one, so I keep a single cadence.
- For a replica that is not new, `Peers` is not compared with the configuration in its
  log: Raft takes the voters from the log, and `Peers` only bootstraps a new group and
  names the transport's addresses. A check against the log belongs with configuration
  changes, which replacing a replica needs.
- `ErrTooBig` compares the entry's data, envelope included, with `wal.MaxEntryData`,
  which is what the log limits (the data of one entry, 64 MiB); the record's own
  header is not counted against it.
- `TestMessagesFollowTheLog` checks the log as the loop sees it after `Persist`, not
  the disk; a sync that is missing is the power-cut test's to catch.

### After the third review

A third independent review, of the second round of fixes, found no blocker and three
things to fix:

1. With the rules recorded before the log, a new start refused with `ErrNotNew` had
   already written the rules file. A replica that is not new and had lost only its
   rules file (which refuses its start) could then be given other rules by one wrong
   start as new, and would replay its log with another lease. Now a new replica
   compares its rules first, writing nothing, then opens its log, and records the
   rules only once the log is accepted as new. `TestStartRefusals` starts such a
   replica as new with other rules: it gets `ErrNotNew`, and no rules file appears.
2. The power-cut test checked whether the power was off before it recorded a
   successful result, so a command acknowledged just before the cut could go
   unrecorded and unchecked. A successful result is now recorded first.
3. My notes from the second review claimed more than the test showed (see item 2
   there, now corrected). `TestCutShortNewStartCanBeRedone` shows that a start cut
   short after the log is created and closed, with or without its rules, can be redone
   as new, which was true before any of these changes; only its last case (other rules
   recorded: refused, and no log made) depends on the order.

The smaller points:

- Once Raft's first state has reached the log, a start cut short can't be redone as
  new (`ErrNotNew`); the replica is then started as not new, which no test covers
  yet. The comment in `Start` now says only what holds.
- A replica that is not new, started as new with other rules, now gets `ErrOtherRules`
  rather than `ErrNotNew`; either refuses it, and the notes say which comes first.
- The power-cut test's callers now wait a tick after an error, and report the
  replica's own error if it stops before the cut.
- The cut-off leader test's comment said "applied once"; it now says what the test
  shows.

### After the fourth review

A fourth independent review, of the third round of fixes, found no blocker and one
thing to fix, which matters most of all the reviews' findings: the explicit rule for
`ErrNoLog` had a hole. A replica whose log was lost but whose rules file survived
could be started as new with the same rules, and would bootstrap an empty log. With
an empty log it votes as if it had never acknowledged anything: in a group of three
where it and the leader held a committed command, the leader's loss and its vote
could elect the replica without the command, and the command would be overwritten.
Now a new start that finds rules recorded opens the log without creating it, and
gets `ErrNoLog` if there is none (after the sixth review, in one open; at first by a
probe before the real open). Once the log's `Open` with `Create` returns, the log and
its directories survive a power cut (the log's `TestCreateIsAtomic`, which creates it
under missing parents too), and the rules are written only after that, so recorded
rules with no log can only mean a lost log. `TestStartRefusals` starts such a replica
as new: `ErrNoLog`, and no log is made.

The smaller points:

- A start cut short in the middle of Raft's first `Persist` would leave entries
  without their hard state. A new group's first state (its configuration entries and
  hard state) fits in one frame, so `SaveAll` writes it as one `Save`, which the log
  keeps whole or not at all. Anticipated, not yet encountered; no test covers it.
- That a new start refused with `ErrNotNew` changes nothing in the log was a property
  of the storage, not checked here. `TestStartRefusals` now compares the names and
  bytes of the log's files before and after each refused new start: with the rules
  recorded and with them missing.

### After the fifth review

A fifth independent review, of the fourth fix, found no blocker and four things to
fix, all fixed:

1. The notes and `Config.New`'s comment said a lost log always refuses a start; that
   holds only while the rules file survives. Both now say that a replica that lost
   both can't tell, and only the operator stops it being started as new.
2. The before-and-after check of the log's files did not cover the refused start that
   goes through the probe; it now does.
3. The claim that recorded rules imply a durable log rested on the log's creation
   being durable once it returns; the notes now cite the log's test that shows it.
4. The probe added "replace it" to any error, so a replica started twice by mistake
   (its lock held) would have told the operator to replace a healthy replica. The
   advice now comes only with `ErrNoLog`.

I also added, on my own, a sentence on the probe: it closes the log before the real
open, and a process that takes the lock in between makes that open fail. (The sixth
review showed that this claimed too much; see there.)

### After the sixth review

A sixth independent review, of the fifth round of fixes, found no blocker and two
things to fix:

1. A bullet of the fourth review's section had slipped under the fifth's heading; it
   is back in its place.
2. No test had a log directory that exists but is empty, which is what a replaced
   volume looks like. `TestStartRefusals` now starts such a replica, new and not new,
   with its rules recorded: `ErrNoLog` both times, and nothing is written there.

The smaller points:

- The probe opened the log, closed it, and opened it again; a directory wiped in
  between (no lock is needed for that) would have been created afresh and started
  empty. There is now one open: a new start that finds its rules recorded opens the
  log without creating it, and requires it to hold no state.
- The narrower "replace it" advice was pinned by no test. `TestStartRefusals` now
  checks that a second start while the replica runs is refused without it, and that
  the lost-log refusal gives it.
- What a lost log can't stop is now said as "its log and its rules file", not its
  whole state directory: losing the file alone is enough.

### After the seventh review

A seventh independent review, of the sixth round of fixes, went through every
combination of recorded rules (none, the same, other), log (absent, an empty
directory, created and empty, holding state) and `New`, and found each one refused
as intended or started safely. It found nothing above a nit, so the reviews end here.
The nits:

- The second start while the replica runs was refused by `ErrNotNew`, so the log's
  lock was not what the test showed. A second copy started not new is now also
  refused, by the lock (`wal.ErrInUse`).
- The empty-directory case now also checks that the advice to replace the replica
  comes when it is started as new, and not otherwise.
- "How it works" and the `TestStartRefusals` bullet now say what the code and test do.
- A start not new on a log that was created but holds nothing (a first start cut short
  before its first `Persist`, then restarted without `New`) is not refused: the
  replica starts with no configuration. Alone it never elects anyone, silently; in a
  group of three it catches up from the leader, which is safe, since it acknowledged
  nothing. I keep it allowed, because that is how a replica will join an existing
  group once configuration changes exist; the operator's rule for a cut-short first
  start is to start it as new again. Anticipated, not yet encountered.

### Not yet

- Configuration changes beyond the ones a new group starts with: replacing a replica
  (the explicit rule for `ErrNoLog`) needs them, and comes with the failure test.
- Snapshots and compaction (and installing a snapshot a replica is sent), the gRPC
  transport, `cmd/assignd`, and the boot-ID marker's use in it.
- A count of the messages `Step` drops.

