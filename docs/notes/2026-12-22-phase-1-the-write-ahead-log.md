## 2026-12-22: Phase 1, the write-ahead log

The second part of Phase 1 is the replica's write-ahead log, in `internal/raftnode/wal`,
on its own: the Raft node that uses it comes next. It keeps what Raft needs across a
restart: the log entries, the hard state (term, vote, commit index) and the latest
snapshot.

### How it works

- **Segments of frames.** The log is a directory of segment files. Each write the log
  makes is one frame: a header, then its records. The header holds the body's length, a
  CRC-32C of the body, and a CRC-32C of the length with the segment's number and the
  frame's offset, so a frame is valid only at its own place: a stale block of another
  segment can pass for one only if that segment had the same number, on a file system
  that shows old blocks after a crash (see "2026-12-22: the log, changes after a fourth
  review"), and a frame hidden in a client's data passes only if it was built for the
  exact segment and offset where it lands, which would make the replica refuse its log
  (a risk to availability, not to safety). `Save` writes its entries and the hard state
  as one frame and syncs the file before it returns, so nothing is acknowledged before
  it is on disk, and a crash leaves all of a `Save` or a torn frame. After 64 MiB, a new
  segment starts with a copy of the hard state and the snapshot's position, synced, and
  the directory synced. If a write or sync fails, the log cuts the segment back to its
  last synced end (or removes a new segment), because Linux may keep the failed bytes in
  its page cache marked as written, where a reopen in the same boot would read them and
  a later sync would report success without writing them.
- **Snapshots.** `SaveSnapshot` writes the snapshot to its own file under a temporary
  name, syncs it, renames it into place and syncs the directory; only then does it add a
  record naming it. The log never names a snapshot that is not on disk. The older
  snapshot is removed only after that record is synced. A snapshot raises the commit
  index to its own index: it holds only committed entries, and Raft can't restart from a
  commit index below its snapshot.
- **Compaction.** `Compact` writes a new base segment (the snapshot's position, the
  entries after it, the hard state) under a temporary name, syncs it, renames it and
  syncs the directory, then removes the older segments. A crash at any point leaves
  either the old segments or a complete base segment; `Open` starts from the newest base
  segment and removes the older ones.
- **Opening.** `Open` reads and checks the whole log before it changes anything. Then it
  repairs what a crash may leave (a torn last frame, a segment that was being created,
  files left by an interrupted snapshot or compaction) and syncs the last segment, so
  that what it returns is durable even if a killed process had left it only in the page
  cache. Raft treats what `Open` returns as durable, so it must be.
- **A missing log is an error.** `Open` creates a log only with `Options.Create`, and
  returns `ErrNoLog` otherwise. A replica that has run before and finds no log must not
  start again from an empty one, which could make it vote twice in one term. A new log's
  directory is synced in every directory above it, and its first segment is written
  atomically like a base segment, so a crash while a log is created leaves no log or an
  empty one, never a damaged one.
- **What Save accepts.** Raft's rules on what is stored are checked, on `Save` and again
  when a log is read back: entries follow on without gaps and in order, terms never go
  back, an entry that matches the log is kept as it is, a differing one replaces the
  tail from its index on, and that tail must not be committed. The term and the commit
  index never go back, and a vote cast in a term never changes. One rule of Raft's is
  not checked: that no entry or snapshot has a term above the hard state's. Within one
  `Ready`, a leader's snapshot is saved before the hard state that carries the new term,
  so the log can't tell that order from a mistake; the Raft library keeps the rule. A
  refused `Save` changes nothing. The checks look at the entries being saved and the
  log's entries next to them, so their cost grows with the entries saved, not with the
  log's length. (A first version checked on a copy of the whole log, so each `Save` cost
  time in the log's length; that was changed before the Phase 1 measurements.) An entry
  may hold at most 64 MiB and one `Save` at most 256 MiB; a snapshot has no limit. A
  failed write makes the log refuse every later call: the replica must stop and reopen
  it. If cutting back the failed bytes failed too, or if `Open`'s own sync fails, the
  error is `ErrUnsafe`: the replica must not reopen the log before the machine restarts.

### Decisions

- **My own log, not etcd's `wal` package or Pebble.** etcd's `wal` lives in the etcd
  server module and brings most of etcd with it; Pebble is a whole storage engine for
  what is an append-only file. The log here is about 1,000 lines, comments included,
  with no dependency, and the tests below are what make it trustworthy. Its plain types
  (entries, hard state, snapshot position) keep it independent of the Raft library's
  protobuf types; the Raft node converts.
- **What a crash may leave, and what counts as damage.** A crash during a write may
  leave any part of that one frame: cut short, with blocks never written (zeros), or
  with its later blocks written and its earlier ones not. It can't leave a valid frame
  after it, because the log writes the next frame only once this one is synced. So in
  the last segment, a frame that fails is a torn write if no valid frame follows it, and
  `Open` drops it: it was never acknowledged. Anything else, such as a failed frame with
  a valid one after it, a damaged older segment, an empty segment that is not the last,
  a log whose only segment holds no valid frame, a gap in the segments' numbers, an
  unknown file (any temporary file but the log's own included), snapshots with no
  segment, or a damaged snapshot, stops `Open` with `ErrCorrupt` and a message that says
  what is wrong, and changes no file. Dropping a write that was acknowledged could make
  a replica forget a vote or a committed entry and break Raft's safety. A replica that
  can't open its log must be rebuilt from the others.
- **The limits of that rule.** Damage to the last frame of the last segment looks the
  same as a torn write, so that frame would be dropped although it was acknowledged. A
  lost last segment, or lost segments before the newest base, can't be told from a log
  that never had them. The outline's failure model is crash-stop, without disk damage.
  Disk damage of that kind is for a lower layer, and the other replicas still hold the
  entries.
- **Entries are kept in memory too**, after the snapshot, to check each `Save` and to
  write the base segment. The Raft node keeps them in its own storage as well, so memory
  holds the log twice until a snapshot.

### How it is checked

- **A crash file system.** The tests run the log on an in-memory file system that can
  lose power or have its process killed. A killed process loses nothing: the kernel's
  page cache keeps what was written, synced or not. A power cut keeps what each file
  synced, plus a random part of what it wrote after, with random 512-byte blocks of that
  part zeroed, as a disk may write some blocks and not others. For each directory it
  keeps the changes (files created, renamed or removed, directories made) synced before
  the cut, plus the first few of the later ones, in order, as a journaling file system
  may write them out before it is asked to. A file whose directory was never synced is
  lost, and so is a directory whose parent is lost. A sync can fail with an I/O error:
  its bytes still read back and a later sync reports success, but a power cut zeroes
  them, as on Linux. A call can be cut short by the power; a cut write keeps half its
  bytes, and a cut create, rename or remove may or may not have happened.
- **The crash property test** (`TestCrashKeepsWhatWasAcknowledged`, rapid): random
  sequences of saves (new entries, replaced tails, new terms and votes), snapshots (of
  committed entries, a leader's past the log's end, and a leader's that disagrees with
  an entry not yet committed) and compactions, with small segments so that segments
  rotate, and a small frame limit so that a base segment takes several frames, as a
  large log's does. (With one frame, a base segment torn by a crash is dropped whole, so
  a test with only small logs could not tell whether `Compact` writes it atomically.)
  The process is killed or the power cut after some calls and during others, and
  sometimes during the next `Open` too. After each reopen, the log must hold exactly
  what was acknowledged; after a call that was cut short, the state before it or after
  it, and nothing in between. After a kill, a power cut must then lose nothing `Open`
  returned. Every test run tries rapid's default 100 sequences; CI's long job tries
  10,000 (about 19 s with the race detector, the build included, in a local WSL run the
  AI tool made).
- **Unit tests:** a round trip on the real file system and on the test one; a missing
  log refused, an existing empty directory not taken as a new log (added on 2026-12-22,
  in "my answers to the open questions"), and a new log's directory surviving a power
  cut; a crash at each call while a log is created, nested directories included, leaving
  no log or an empty one; a failed sync, of a `Save` and of a new segment, not trusted
  by a reopen in the same boot, and `Open`'s own failed sync returning `ErrUnsafe`;
  `Compact` cut short at each call, with base segments of several frames, leaving the
  log as it was; a valid frame inside a torn write, built for another segment at its
  exact offset or for this segment at another offset, not taken for one; hand-built
  segments with valid frames that break each rule `Save` keeps, and a bad header, format
  or record, each refused by `Open`; a replaced tail; each refused `Save` named, writing
  nothing (the files compared byte for byte) and leaving the memory as the disk; a torn
  last write cut short, zeroed from, or with one byte changed at every byte of it, and
  with its first bytes zeroed and its last ones kept; each kind of damage refused with
  its own message and no file changed; what `Open` returns surviving a power cut after a
  killed process; compaction; a leader's snapshot past the end and one that disagrees
  with the log, each raising the commit index; on the real file system, a file cut
  short, and a directory inside the log's directory refused.
- **Fuzzing:** `FuzzOpen` gives `Open` any bytes as a segment, with a snapshot file at
  any position. It must refuse them, or return a log that takes the next entry and
  reopens to the same state plus that entry.
- **Planted faults:** 48, each shown to fail a test (see the pull request). They are a
  missing file sync, directory sync (of the log's directory, its parent or a directory
  above) or rename sync; a `Save` written as two frames; a failed write not cut back, or
  a failed new segment not removed; a base segment, or the first segment, written in
  place; the old snapshot removed first; the snapshot recorded before its file; `Open`
  not syncing what it read; a missing log created anyway; a torn last write refused or
  kept; damage in an older segment, or before a valid frame, taken as a torn write;
  checksums, or a frame's segment or offset, unchecked; `Open`'s failed sync not
  reported as `ErrUnsafe`; a missing segment, an empty segment, a lone damaged segment,
  an unknown file or temporary file, snapshots with no segment or the base flag
  accepted; a directory inside the log's directory passed over; a second vote, a commit
  going back, a committed entry changed, a gap, entries out of order or a `Save` over
  the limit accepted; a matching entry truncating the tail; a refused `Save` that
  changes the memory; a snapshot that does not raise the commit index; and, when a log
  is read back, the hard state, entry or snapshot checks skipped, an unknown record, a
  header of another segment, another format or an oldest segment that is not a base
  accepted.

### What the Raft node must do with it

- Open the log with `Options.Create` only when the replica is new (it has no log and is
  joining for the first time); otherwise treat `ErrNoLog` like `ErrCorrupt`. "New" is
  said explicitly, by a flag or a bootstrap step, and never inferred from an empty or
  missing directory (decided on 2026-12-22: see "2026-12-22: my answers to the open
  questions"). A new replica whose first `Open` was cut short acknowledged nothing, so
  it may open again with `Options.Create`.
- In each `Ready`, call `SaveSnapshot` for a snapshot from the leader first, then `Save`
  with the hard state and entries, all before sending its messages. A `Save` of entries
  after a leader's snapshot needs the snapshot in the log first.
- Keep the cluster's configuration (Raft's `ConfState`) inside the snapshot's data: the
  log stores only the snapshot's index and term.
- Save at most 256 MiB at once, and entries of at most 64 MiB.
- Stop when `Save`, `SaveSnapshot` or `Compact` returns an error, and when `Open`
  returns `ErrCorrupt`, `ErrInUse` (another process has the log open) or an unexpected
  `ErrNoLog`; never carry on. On `ErrUnsafe`, do not reopen the log before the machine
  restarts: a restart of the container is not enough. The node writes a marker holding
  the kernel's boot ID and exits non-zero, and refuses to open the log while the marker
  matches the current boot. (This replaces "stop serving and wait", written here first;
  decided on 2026-12-22: see "2026-12-22: my answers to the open questions".)
- Take a snapshot and `Compact` at a size to be measured with the snapshot time (the
  Phase 1 measurements).
- The log syncs directories, which works on Linux, where the replicas run; the tests run
  on Linux in WSL and in CI.

