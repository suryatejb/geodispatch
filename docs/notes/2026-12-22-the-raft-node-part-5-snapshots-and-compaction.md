## 2026-12-22: the Raft node, part 5: snapshots and compaction

The fifth part keeps the log from growing for ever. Each replica takes snapshots of its
state machine, saves them in its log and compacts the log; a leader sends a snapshot to
a follower too far behind; and a restarted replica starts from its latest snapshot. An
AI tool wrote it (`internal/raftnode/node.go`, `internal/raftnode/storage.go`), and I
have not reviewed it.

### How it works

- **Taking a snapshot.** After a Ready's committed entries are applied, a replica that
  has applied `SnapshotEvery` Raft entries (default 10,000) since its last snapshot
  takes one at the last entry applied.
  - Its data is a small JSON envelope, with a format version: the group's
    configuration and the state machine's own snapshot (versioned on its own, see
    part 1). The configuration is kept in the data, and not only in Raft's metadata,
    as the outline asks, so that the data alone is the replica's whole state.
  - `Storage.TakeSnapshot` saves it in the log (`wal.SaveSnapshot`: the file synced
    and renamed, then the record), compacts the log (`wal.Compact`: a new base segment
    holding what comes after the snapshot, then the old segments removed), and only
    then changes the memory Raft reads: the snapshot set, and the entries up to
    `KeepEntries` (default 5,000) before it dropped, so that a follower a little behind
    still gets entries rather than a snapshot.
  - A state whose snapshot would be larger than the log's largest entry (64 MiB) is not
    snapshotted, and the replica says so: no follower could receive it in one message
    (`MaxMessage`). The log then keeps growing; it is tried again after
    `SnapshotEvery` more entries.
- **Installing a leader's snapshot.** A Ready that carries a snapshot is checked first:
  its data must decode, in a format this version reads, with the configuration Raft's
  metadata gives, and the state machine must restore from it with this replica's
  timing rules. A snapshot that fails stops the replica with `ErrBadSnapshot`, before
  anything reaches its log. One that passes is saved (`Persist`, as before), then
  replaces the state machine, the count of commands applied and the configuration.
- **Reporting a sent snapshot.** After each Ready, a snapshot handed to the transport
  is reported to Raft as sent. The leader then probes the follower: one that received
  it takes the entries after it; one it never reached refuses them, and is sent a new
  snapshot. Without the report, a lost snapshot would leave the leader waiting for
  ever.
- **Restarting.** A replica whose log holds a snapshot restores its state machine from
  it before Raft starts, and tells Raft that the entries up to it are applied.

### Decisions the AI tool made, for me to confirm

- **`SnapshotEvery` 10,000 and `KeepEntries` 5,000**, chosen without a measurement
  yet; the outline's "snapshot time" measurement is still to come.
- **A JSON envelope for the snapshot's data**, with its own format version beside the
  state machine's.
- **A sent snapshot is reported as finished at once**, rather than when the transport
  knows it arrived: the probe that follows finds out either way, so the transport
  needs no report of its own.
- **A state too large to send is not snapshotted**, rather than sent in parts; a
  streamed transfer can come if the state ever grows that large.
- **The log is compacted at each snapshot, taken or installed from a leader**, so that
  the log on disk holds only what follows the latest snapshot.

### How it is checked

- `TestLaggingReplicaCatchesUpFromASnapshot`: with a snapshot every 20 entries and 5
  kept, a follower is stopped while 100 commands commit. The leader's log no longer
  starts before entry 50. The follower restarts, catches up by installing a snapshot,
  and ends with the same state as the others. Then every replica restarts from its
  own snapshot, with at least 80 commands applied, and the group commits another.
- `TestLostSnapshotIsSentAgain`: the first snapshot sent is dropped; the follower still
  catches up from a snapshot.
- `TestBadSnapshotIsRefused`: a snapshot whose data does not decode, one made with
  other timing rules, and one whose data holds another configuration than its metadata
  each stop the replica with `ErrBadSnapshot`, and none reaches its log. Its first
  subtest, "undecodable", is the old `TestSnapshotIsRefused`, kept unchanged but for the
  error's new name (`ErrSnapshot` became `ErrBadSnapshot`, because a snapshot is now
  refused only when it can't be restored). Two planted faults show that its own
  checks still catch what they caught before: one saves a leader's snapshot before
  restoring it ("the refused snapshot reached the log"), and one stops the replica with
  an error that isn't `ErrBadSnapshot`. Both are in the 2026-12-23 evidence
  (`proofs-snap2` and later). On 2026-12-23 I accepted the proposal (my answer 10) on
  that condition; I have not reviewed the change.
- `TestSnapshotDataFormat`: the envelope's round trip; a later or earlier format, an
  unknown field, and data that is not JSON are refused.
- `TestTooLargeStateIsNotSnapshotted`: with the limit lowered, no replica takes a
  snapshot, and the group goes on.
- `TestTakeSnapshotCompactsTheLog`: after a snapshot at 45 of 50 entries of 1 KiB, the
  log's segments hold less than 10 KiB, the memory keeps the entries after 40, and a
  restart starts from the snapshot with the entries after it.
- `TestAcknowledgedCommandsSurviveAPowerCut` now runs twice: as before, and with a
  snapshot and a compaction every 16 entries, so that the power cut can land in a
  snapshot's writes. Every acknowledged command survives both.

### After the first review

An independent review found no blocker, 4 points to fix and 7 nits.

1. **The size limit counts only the snapshot's data.** The log puts no limit on a
   snapshot: the limit is for the message to a follower, and each Raft message is sent
   on its own. `MaxMessage` leaves 1 MiB above the largest data. A new test,
   `TestLargestSnapshotFitsAMessage`, shows that a message with the largest snapshot,
   with every other field and a nine-member configuration at its largest, fits.
2. **Installing a leader's snapshot had no test against a power cut.** The log already
   raises its commit index to a snapshot's when it records one, and drops the entries
   the snapshot replaces, as Raft does (`setSnap` in the log). So a cut after the
   snapshot is saved but before the hard state reopens with the snapshot and a commit
   index Raft accepts. `TestPowerCutDuringASnapshotInstall` now cuts the power after
   each write of an install, reopens the log and starts Raft from it. Every cut
   reopens either the old log or the snapshot, never anything between.
3. **The power-cut test's guard counted any lost file.** It now counts bytes lost from
   the log's segments apart from those lost from snapshot and temporary files. The run
   without snapshots needs log records lost, as before. The run with snapshots accepts
   either, since a cut in a snapshot's writes is what it is for. Each write of a
   snapshot is now cut on purpose too: `TestPowerCutDuringTakeSnapshot` cuts after each
   write of `TakeSnapshot`, and every entry and the commit index survive each cut.
4. **The notes claimed results not yet run, and an out-of-date status.** The planted
   faults are now run, and the text above names their evidence. The evening entry below
   has a later note.

Nits:

- The too-large-state test restores the limit after the replicas stop, and checks that
  the log was not compacted. Raising the limit mid-run to see a snapshot follow would
  race with the replicas reading it, so that part is not tested.
- The lagging-replica test now checks that each restarted replica's log begins after
  its snapshot. That the log on disk is compacted is `TestTakeSnapshotCompactsTheLog`'s
  (the second review found the first check could not fail; see below).
  A start that finds an undecodable snapshot in its own log is still not tested; it
  goes through the same `restore` as a leader's snapshot.
- Snapshot data followed by anything else is refused.
- Not changed, but written down here: proposals waiting when a snapshot is installed
  get their answer only when their time runs out, and that answer is still "outcome
  unknown". Taking a snapshot blocks the replica's loop while the state is encoded and
  written (the second review adds: so does installing one). Around a snapshot, the
  memory used is a few times the state's size (the second review corrects the count
  below). Reporting a snapshot as sent before it arrives can
  cost a second send if the transport reorders messages. The Phase 1 measurements will
  include the time a snapshot takes.

### After the second review

A second independent review found no blocker, two should-fix items and eight nits.

- **Should-fix: an installed snapshot did not compact the log.** Only a snapshot the
  replica took did, so after a partition a follower kept the entries the leader's
  snapshot replaced on disk, and replayed them at every restart, until its own next
  snapshot. Now `Persist` compacts the log after it saves an installed snapshot and the
  hard state, before the memory Raft reads changes. `TestInstalledSnapshotCompactsTheLog`
  checks that the first segment is gone and the segments shrink from over 50 KiB to
  under 4 KiB; `TestPowerCutDuringASnapshotInstall` now cuts the power after each of 4
  writes (3 before), the compaction's included, and every cut still reopens as the old
  log or the snapshot. The lagging-replica test's check that the restarted log begins
  after its snapshot could not fail (memory always begins there after a snapshot); it
  now checks on disk that each replica's first segment was removed.
- **Should-fix: the notes claimed a gate result before it existed.** A paragraph at the
  end of the 2026-12-22 evening entry said #17 had been through its gate; it is
  removed, and the gate's outcome goes in the 2026-12-23 entry once it is known. A line
  that read as if I had accepted the change itself now says I accepted the proposal.
- Nits answered: a snapshot is refused while the replica's configuration is not yet
  known (a restart before the configuration entries apply again; unreachable today);
  the too-large-state test now requires a refused snapshot (`Status.Refused`) rather
  than passing if no snapshot were ever tried; a round trip with `<`, `&`, `>`, U+2028
  and U+2029 in a vehicle ID, which the JSON envelope escapes, restores the same state.
- Nits written down, not changed:
  - Memory. At a snapshot the state is copied by the machine's encoder, by JSON's
    working buffer and its result, by the Raft encoding, and by the memory storage's
    clone, which is discarded; each send to a follower clones it again. A state over
    the limit is still encoded in full every `SnapshotEvery` entries before it is
    refused, so the peak follows the state's size, not the limit. Checking the
    machine's size before building the envelope would avoid that.
  - Installing a snapshot blocks the loop too (restoring, then writing up to 64 MiB),
    which could start an election; CheckQuorum and PreVote limit the damage. The
    planned measurements include the install's time.
  - The power-cut tests start from one segment and no earlier snapshot, so some states
    are not produced by a cut here: several old segments, an older snapshot file
    being removed, an install over an existing snapshot. The log's own
    `TestCompactIsAtomic` cuts at every call of a compaction, also with a base segment
    of several frames; the rest is by reading `wal.go`.
  - In the power test, a fresh segment's whole size counts as log records lost,
    although it holds only a header, the hard state and the snapshot's position. With
    64 MiB segments no test rolls a segment today.

### Not yet

- Measuring snapshot and compaction times, with the failure test.
- Reporting an unreachable peer to Raft (it would only stop the leader from sending
  entries to a peer that is down, within Raft's flow control anyway).
- Sending a snapshot larger than one message.

