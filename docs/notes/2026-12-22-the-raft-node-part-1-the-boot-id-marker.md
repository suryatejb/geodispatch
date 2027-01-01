## 2026-12-22: the Raft node, part 1: the boot-ID marker

The first part of the Raft node keeps the log closed after `ErrUnsafe` until the machine
restarts, as I decided in "After `ErrUnsafe`: a boot-ID marker, then exit". An AI tool
wrote it (`internal/raftnode/bootmark`), and I have not reviewed it.

### How it works

- `Marker.Check(bootID)` runs at start, before the log is opened:
  - it takes an exclusive lock on a file in the state directory, which the replica
    keeps until it exits, so no second process reads or removes this replica's
    markers while a replica that may still write one is alive;
  - it refuses the start if the tmpfs directory is not on a tmpfs or ramfs
    (`ErrNotTmpfs`), since a marker there would outlive the machine or die with the
    container;
  - it reads every marker (on the tmpfs, on disk, and a temporary disk file an
    interrupted write left) before it removes any;
  - a marker of this boot refuses the start (`ErrSameBoot`);
  - a marker that can't be read, isn't a regular file, or makes no sense refuses it
    too (`ErrUnreadable`), and the error names the file. A temporary disk file is
    named with its boot: one of this boot refuses the start whatever it holds, and
    one of an earlier boot is removed;
  - markers from earlier boots are removed, and the directory synced; a removal or
    sync that fails refuses the start.
- `Marker.Exit(bootID, cause, w)` is what the replica does on `ErrUnsafe`. It writes the
  marker, says what happened, and returns a non-zero status for the process to exit
  with. When no marker could be written anywhere, it says loudly that nothing stops a
  restart in this boot from opening the log.
- `Marker.Write(bootID)` writes the marker to two places:
  - the tmpfs directory first, with no sync, so a process killed while writing the
    disk copy has already left one;
  - then the state directory on disk: a temporary file, synced, renamed into place,
    and the directory synced. A failed attempt keeps what it left.
- `BootID` reads `/proc/sys/kernel/random/boot_id` and checks that it is a UUID.
- The process that calls `Check` at start and `Exit` on `ErrUnsafe` is `cmd/assignd`,
  in a later part. Until then nothing calls them, so the log is not yet guarded.

### Decisions the AI tool made, for me to confirm

- **Both places, not "the tmpfs if the disk fails".** I decided the tmpfs as the
  fallback when the disk write fails. The marker now goes to both, tmpfs first. This
  is a superset of my rule. The tmpfs copy holds when the disk is failing, and it
  holds against a kill during the disk write. The disk copy holds if the tmpfs was
  lost with the container.
- **The disk copy is synced, file and directory.** This was one of the three details I
  had not decided. The first version did not sync, on the reasoning that the page
  cache holds the marker within the boot. Its review showed that reasoning was wrong:
  after a writeback error, Linux marks the pages clean, so they can be evicted, and an
  unsynced marker could vanish within the same boot. A sync that fails counts as a
  failed write.
- **The marker is in the state directory**, which is outside the log's directory, as
  decided.
- **A marker from an earlier boot is removed**, as proposed, after every marker has
  been read.
- **A marker that can't be read refuses the start.** That is the safe reading the notes
  anticipated, and it needs an operator after a restart. The disk write goes through a
  temporary file and a rename, so a power cut during it does not leave a broken marker
  that would refuse every start after the restart.
- **The state directory is locked from the check until the process exits.** A replica
  that starts while another on the same directory is still alive could otherwise remove
  the marker the other is about to write.

### Still to settle (anticipated, not yet encountered)

- A container sees the host's boot ID in `/proc`, because that file is not namespaced.
  Sandboxed runtimes (gVisor, Kata) give each sandbox its own kernel and boot ID, while
  the host's page cache outlives it. This is to be checked when the replicas run in
  containers (Phase 6).
- The tmpfs must outlive the container but not the machine. In Kubernetes that means a
  directory on the host's `/run`, mounted into the pod. The check refuses a directory
  that isn't a tmpfs, but it can't tell the host's tmpfs from one private to the
  container.

### How it is checked

19 tests on a real disk (a temporary directory) and the machine's tmpfs (`/dev/shm`),
with a wrapper that makes chosen calls fail. A failed write in that wrapper leaves half
the data in the file, as a real one may. They cover:

- the marker written to both places, refusing the same boot, and still refusing when
  the tmpfs copy is gone;
- markers from an earlier boot removed, with or without a leftover temporary file;
- a disk write failing (at the directory, the write, the sync, the rename, or the
  directory sync): the start is refused by the temporary file the write left, if any,
  and without it by the tmpfs copy; after a restart nothing left on disk refuses it;
- a tmpfs write failing, or a tmpfs directory not on a tmpfs: the disk copy refuses
  the start;
- both writes failing (`ErrNotWritten`, naming both places);
- seven kinds of unreadable marker in each place, a failed read, a directory, a
  dangling link, and a state directory that is a file, each refusing the start;
- this boot's marker anywhere refusing the start before any earlier marker is removed;
- a failed removal, or its failed sync, refusing the start;
- the state directory's lock, and its release when a check refuses;
- `ErrNotTmpfs`, and the tmpfs test on `/dev/shm` and on the source directory;
- bad boot IDs and directories refused;
- the boot ID read from the kernel;
- `Exit` in a child process: a non-zero exit status, what it says, and the next start
  refused (or, when nothing could be written, the warning).

The first version had 16 planted faults, each caught
(`evidence/2026-12-22/proofs-bootmark` and `proofs-bootmark-b`). The reworked version
has 26, each caught on a clean copy of `d6be350` (`proofs-bootmark2`, and
`proofs-bootmark2b` for one whose first planting did not build). Among them: the tmpfs
copy not written, the disk copy not written, not synced, or its directory not synced;
the lock not taken, or kept after a refused check; links followed; this boot's
temporary file not looked at; a marker removed before the refusal; the exit status 0;
and the tmpfs test always saying yes.

### After the second review

A second review, of the reworked version, found no blockers and five should-fix
findings, all fixed:

- **Replicas sharing the tmpfs directory.** Three replicas on one machine, or pods
  sharing the host's `/run`, would have shared one marker there: one replica's failure
  would have refused every replica's start. Each replica now has an ID, and its tmpfs
  marker is named with it.
- **Two writes at once.** Two calls that both got `ErrUnsafe` could write the same
  temporary file at once, and leave a cut-short marker behind. Writes in one process now
  take turns.
- **The lock and the garbage collector.** An unreachable open file may be closed by the
  garbage collector, which would release the lock without a sign. `Check`'s doc says the
  caller must keep the lock until it exits.
- **A cut-short temporary file of this boot.** It was passed over, on the reasoning that
  the tmpfs copy decides; but that copy may be the one lost with the container. The
  temporary file is now named with its boot ID, and one of this boot refuses the start,
  whole or not. One of an earlier boot is removed.
- **A failed rename.** It removed a temporary file that was whole and synced; it now
  keeps it, as a marker of this boot.

Its nits, also fixed: the write does not follow a symbolic link; a tmpfs directory
inside the state directory, or the other way round, is refused; the boot ID is
read once, at start; the exit test checks that both copies were left; and the
state-directory test checks where the refusal came from. One nit is answered, not
changed: the tmpfs test uses the source directory as a directory that is not a tmpfs,
which holds in CI and in WSL.

Three tests were added (replicas sharing the tmpfs, writes that do not overlap, a write
that does not follow a link), and one case: this boot's temporary file, whole, cut
short, or empty, refusing the start.

32 planted faults, each caught on a clean copy of `fde47cd`
(`evidence/2026-12-22/proofs-bootmark3`, and `proofs-bootmark3b` for one whose first
planting did not build). They are the 26 earlier ones, with two dropped whose code is
gone and one merged into a stricter one, plus the new ones: a shared tmpfs name, writes
that overlap, a temporary file not named with its boot or of this boot passed over, an
earlier one kept, a failed rename removing its file, links followed, nested directories
accepted, and any replica ID accepted.

### After the third review

A third review found no blockers and four should-fix findings, all fixed (the second
bullet holds two):

- a failed disk write removed its temporary file, which `Check` would have taken as a
  marker of this boot, whatever it held; a failed attempt now keeps what it left;
- the notes said a cut-short temporary file was not refused, and that a failed attempt
  removed what it left; both are corrected above;
- `Exit` said a copy kept the log closed when nothing had been written, because the
  replica or boot ID was not valid; that case is now `ErrNotWritten`, with the warning.

Its nits: both directories must be absolute paths; the lock file is opened without
following a link, with a test; the test file builds on Linux only, where its
`/dev/shm` and `/proc` are; the replica ID's doc says it must be unique among the
replicas sharing the tmpfs, shard included; a test checks that an earlier boot's
tmpfs marker is removed; and the doc names the case of a temporary file that can't be
removed, which refuses every start until an operator removes it. Two are answered,
not changed: `Exit` has no deadline, as a process stuck in a disk sync can't be
stopped from inside it, and the tmpfs copy is written before the disk one (the doc
now says so); and in the failed-disk-write test the refusal may come from the disk's
leftovers as well as the tmpfs copy, which the test's comment now says (after the
fourth review, the test checks each separately).

36 planted faults, each caught on a clean copy of `f4242a9`
(`evidence/2026-12-22/proofs-bootmark4`): the 32 of `proofs-bootmark3`, less the one
that expected a failed write to remove its file, plus a failed write removing it, an
invalid ID not reported as nothing written, relative directories accepted, the lock
taken through a link, and an earlier boot's tmpfs marker kept.

### After the fourth and fifth reviews

A fourth review, of the changes above alone, found no blockers, two should-fix
findings and five nits, all fixed:

- the failed-disk-write test now removes the temporary file after the first refused
  start, and checks that the tmpfs copy alone refuses the next one, naming it;
- a relative tmpfs directory is a bad-config case, and each case must come back as
  `ErrNotWritten` from `Write`, relative ones saying "absolute";
- the lock-link test checks for `ELOOP`; `Exit`'s warning is tested with a relative
  directory too; the docs say `Lock` refuses a link; a count in these notes is fixed.

A link at the lock file refuses every start, after a restart too, until an operator
removes it; the error now says so, and `Check`'s doc names the case. A fifth review, of
those fixes, found no blockers and two should-fix findings, both fixed: the
relative-directory tests now run in a directory of their own (a planted fault had left
directories in the package's directory), and this section records the reviews. Its
nits are fixed too: the first refusal after a failed disk write must name the temporary
file when one was left; the lock's errors are all wrapped, with the name given once;
and `Check`'s doc names the lock-link case. A sixth review, of those fixes, found no
blockers and no should-fix findings; its nits are fixed here. Not tested: a lock
failure other than the lock being held, which the real file system can't be made to
give.

40 planted faults, each caught on a clean copy of `3d37bff`
(`evidence/2026-12-22/proofs-bootmark5`): the 36 above, plus the tmpfs marker not read,
a relative tmpfs directory accepted (in the bad-config test and in `Exit`'s), and the
lock link's error not saying what to do. On the final commit, the same 40 and a 41st,
this boot's temporary file not read first (`proofs-bootmark7`).

