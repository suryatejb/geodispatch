## 2026-12-22: the Raft node, part 2: the log as etcd Raft's storage

The second part of the Raft node runs etcd Raft (`go.etcd.io/raft/v3`, v3.7.0) on the
replica's write-ahead log. An AI tool wrote it (`internal/raftnode/storage.go`), and I
have not reviewed it.

### How it works

- `OpenStorage(fs, dir, isNew)` opens the log and loads it into a `raft.MemoryStorage`,
  which is what Raft reads:
  - the log is created only when `isNew` says the replica is joining for the first
    time. A replica that is not new and has no log gets `ErrNoLog`: its disk was lost or
    emptied, and it must be replaced, not restarted as new. A replica started as new
    whose log holds state gets `ErrNotNew`;
  - every other error from the log (`wal.ErrCorrupt`, `wal.ErrInUse`,
    `wal.ErrUnsafe`) is returned as it is, and the replica stops.
- `Persist(ready)` runs before the Ready's messages are sent. It saves the leader's
  snapshot first, then the hard state and the entries, and only then updates the memory
  Raft reads. If the log fails, the memory is left as it was, and the replica must stop.
  - Entries that one write can't hold (the log's frames are at most 256 MiB) are saved
    by the log's new `SaveAll` in several writes, each synced, with the hard state in
    the last. A crash between two leaves entries without the vote or commit that came
    with them, which Raft accepts: entries received, not yet acknowledged.
  - `Storage` offers only Raft's reads, `Persist` and `Close`: the memory is not
    exposed, so nothing can change it without the log.
- The snapshot the log keeps is the whole Raft snapshot, encoded: its index and term,
  the cluster's configuration (`ConfState`), and the state machine's data. A restart
  recovers the configuration with it, and refuses (`wal.ErrCorrupt`) a snapshot whose
  own index and term are not the ones the log names.
- Each entry's Raft type is kept, so configuration changes replay as configuration
  changes after a restart.

### Decisions the AI tool made, for me to confirm

- **etcd Raft v3.7.0**, the latest release. It uses the current protobuf API (pointer
  fields), so the tests compare entries by value, as Raft reads them, not by which
  fields were set.
- **Memory after disk.** Persist changes nothing Raft can read until the log has it.
- **`ErrNotNew`**, a refusal I added beside the decided `ErrNoLog` rule: a replica that
  has run before must not be bootstrapped again by being started as new.

### How it is checked

- `TestReplicasRestartFromTheirLogs`: three replicas of etcd Raft on real logs, in one
  process, for 12 seeds. Each run has 600 steps with 15% of messages dropped, messages
  reordered, commands proposed and replicas restarted at random, then 300 quiet steps.
  - After every restart, what the replica reads back must equal, exactly, a plain
    `MemoryStorage` that was given the same Readies: hard state, configuration,
    snapshot, and every entry.
  - At the end, all replicas must have applied the same commands in the same order.
  - In one run, each seed made 19 to 33 restarts and committed 22 to 48 commands. The
    counts vary between runs of the same seed: etcd Raft draws its election timeouts
    from its own source, which a test can't seed. So a failure can't be replayed from
    its seed, and each planted fault is run three times.
  - What this test does not reach: no snapshot and no configuration change beyond the
    first ones happen in it, and a follower's tail is overwritten rarely (twice in the
    12 seeds of one run). The tests below cover those cases one by one.
- `TestLeadersSnapshotSurvivesARestart`: a follower installing a leader's snapshot
  with a configuration, with entries after it (one of them a configuration change),
  then a newer snapshot past the log's end. It is checked in memory and after each
  restart.
- `TestANewReplicaIsSaidSoExplicitly`: no log, an empty directory, a log with state
  started as new, and a new replica whose first start saved nothing.
- `TestLogErrorsStopTheReplica`: `wal.ErrInUse`, `wal.ErrCorrupt`, and a snapshot naming
  another position, which is refused twice in a row (so the refusal released the log).
- `TestFailedPersistLeavesMemoryAsItWas`: syncs that fail, each on a fresh log: the
  entries', the snapshot's, and the entries' after a snapshot that was saved. None of
  them reaches the memory Raft reads, and the error is the failed sync, not
  `wal.ErrUnsafe`: the log could undo what failed (it cut a segment's failed bytes off;
  a snapshot's temporary file Open removes), so a restart of the process may reopen it.
- `TestOverwrittenTailIsReplaced`: entries 1 to 5 in term 1, then 3 and 4 in term 2,
  as a new leader sends them; checked in memory and after a restart.
- `TestPersistSplitsWhatOneWriteCannotHold`, and in the log `TestSaveAllSplits...` and
  `TestSaveAllCutShortLeavesAPrefix`: with the frame limit lowered for the test, 20
  entries are saved in several writes and read back; a crash or kill at each call
  leaves the old hard state with the first entries, or everything. In
  `TestSaveAllCutShortLeavesAPrefix` the new hard state is a new term and vote, with a
  commit the first batch holds, so the log's own checks don't hide one saved too early.
- `TestSaveAllRefusesAsAWhole`: a `SaveAll` refused for a commit past the end, entries
  out of order in a later batch, or an entry too big in a later batch returns that
  error, changes no file, and the log takes the next call.
- `TestSaveAllFitsTheLimitExactly`: every frame limit from 200 to 400 bytes with entries
  of 0 to 40 bytes and a hard state; no batch is too big, every batch but the last is
  as full as it can be, and some fill the limit to the byte (86 frames).

12 planted faults, each caught on a clean copy of `695a865`
(`evidence/2026-12-22/proofs-pr14`):

- the snapshot saved after the entries;
- the configuration dropped from the snapshot;
- the entry type dropped;
- the hard state or the entries not saved;
- the memory updated before the disk;
- the memory's entries or hard state not updated;
- "new" inferred from a missing log;
- a log with state accepted as new;
- a refused open keeping the log locked;
- a snapshot at another position accepted.

### After the first review

An independent review found no blockers, four should-fix findings and four nits, all
fixed:

- the cluster test reached less than these notes said (no snapshots, two overwritten
  tails), so the claim is narrowed and the cases have their own tests;
- its counts are not reproducible from the seed, as said above;
- a Ready's entries were saved in one write, which the log refuses over 256 MiB; they
  are now split, and a proposal over 64 MiB (`wal.MaxEntryData`) is to be refused by
  the node before it reaches Raft;
- the memory Raft reads was exposed, so a caller could change it without the log;
- the failure cases share no log, assert the error, and include a snapshot saved
  before the entries fail.

### After the second review

A second review, of those fixes, found no blockers, three should-fix findings and four
nits, all fixed or answered:

- a `SaveAll` that the checks refused in a later batch left the first batches saved,
  and the log open; it now checks everything before its first write, and a later write
  that fails all the same makes the log refuse every call after it;
- the crash test could not see a hard state saved too early, since the log's own
  commit check refused it first; its new hard state is now one the log would accept;
- nothing tested the size arithmetic at the limit; the sweep above does;
- the notes are corrected (the snapshot's failure is not a cut), the reserved room for
  the hard state is commented, and the 64 MiB refusal is in "Not yet".

### After the third review

A third review, of those fixes, found no blockers, one should-fix finding and three
nits, all fixed:

- an entry too big for a lowered frame limit was refused only when its batch was
  built, after earlier batches were saved; every entry's size is now checked first;
- with that, a later batch can fail only to write, which already makes the log refuse
  further calls, so the second guard I had added could not be reached, and no test
  could show it working; it is gone, and the doc says why;
- the refusal test names the error each case must give and checks that no file
  changed; the sweep checks that every batch but the last is full; a test is named.

A fourth review, of those fixes, found no blockers, one should-fix finding and two
nits. Its should-fix: nothing tested the size check at its edge, so three wrong
versions of it (without the room for the hard state, with `>=`, and with one byte
less room) passed. `TestSaveAllSizeCheckAtTheEdge` now saves a last entry of 246 bytes
at a 300-byte limit and refuses one of 247. Its nits: the sweep takes the hard state's
size from its encoding, and the doc says the size check keeps room for a hard state
(also when there is none: a few bytes, refused only within 29 bytes of the limit).

27 planted faults, each run three times on a clean copy of the final commit
(`evidence/2026-12-22/proofs-pr14f`): the 12 of `proofs-pr14`, plus Persist in one
write, an overwritten tail not saved, the snapshot in memory before the entries are
saved, and in `SaveAll` the hard state saved first (two tests), no split, the frame
limit ignored, the checks skipped, no room for the hard state, the entry header
counted short, the size not checked first, batches cut short, and the size check
without the room for the hard state, with `>=`, and one byte short.

### Not yet

The node loop is not here yet: ticking, sending messages, applying committed commands to
the state machine, proposing and waiting. Nor are the transport, taking snapshots and
compacting. Those are the next parts. A proposal over the log's 64 MiB entry limit
(`wal.MaxEntryData`) must be refused by the node before it reaches Raft: until then,
such an entry would stop the replica at every restart. The boot-ID marker that keeps
the log closed after `wal.ErrUnsafe` is a separate part (part 1); the process that uses
it comes with `cmd/assignd`.

