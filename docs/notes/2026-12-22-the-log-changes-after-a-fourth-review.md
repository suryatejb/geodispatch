## 2026-12-22: the log, changes after a fourth review

Before the Raft node, I had the log's last changes (the third round of review fixes)
and its final state reviewed again, by an AI reviewer that had not seen it before. It
found no blocker, four things to fix and seven nits. An AI tool made the changes below
and ran the checks; I have not reviewed them.

### What changed

- **Every `ErrUnsafe` path is tested.** Two had no test: a failed write or sync that
  can't be cut back, and a failed new segment that can't be removed. Removing either
  `ErrUnsafe` passed every test. `TestFailedCutBackIsUnsafe` now fails each on the test
  disk, which can now fail a truncate or a remove. `TestFailedSyncIsNotTrusted` also
  checks that a failed sync whose cut back works is not `ErrUnsafe`.
- **The docs no longer say to reopen after `ErrUnsafe`.** `Save`'s doc said that after
  any error the replica must reopen the log, and the error every later call returns said
  the same. Both now say not to reopen after `ErrUnsafe`. The doc also said that a
  refused `Save` makes the log refuse later calls; it doesn't, and the doc now says so.
- **`Open` locks the log's directory, until `Close`.** It takes an exclusive `flock` on
  the directory itself, without waiting, before it reads anything, so the log needs no
  lock file. A second `Open`, in this process or another, gets `ErrInUse` and changes
  nothing. Without the lock, a second `Open` on a running log could cut off as torn a
  frame the running log was writing; the running log's next frame would then land at an
  offset its header was not built for, and the next `Open` would drop it, although it
  was acknowledged. The lock is a `flock`, which belongs to the open directory, not to
  the process. A classic POSIX `fcntl` lock belongs to the process: it would let a
  second `Open` in the same process through, and closing any descriptor of the directory
  would drop it. The kernel releases a `flock` when the process ends. `OS.Lock` works
  only on Linux and refuses elsewhere. `TestLogIsLocked` checks the lock on the test
  disk, `TestSecondOpenInTheSameProcessFails` on the real one, and
  `TestLockIsHeldByAnotherProcess` starts the test binary again as a second process that
  holds the log: `Open` here is refused, and once that process is killed, without
  closing anything, `Open` succeeds. Two tests left a log open, and the lock caught
  them; they now close it.
- **The log needs a local file system.** It relies on Linux's rules for syncing files
  and directories, and on `flock`, which Linux emulates on NFS with locks on the server,
  under other rules. The log is not checked on a network file system, and the Raft node
  must keep it on a local disk (on AWS, an EBS volume, not EFS).
- **A seed reproduces a power cut.** The test disk drew its random numbers while going
  through its files in Go's map order, which changes from run to run; it now goes in
  name order. `TestCrashIsReproducible` cuts the power with the same seed 20 times over
  four files with bytes not yet synced, and requires the same bytes each time.
- **Kills are called kills.** Two tests said "the power fails" where the process is
  killed. In the test disk, a call cut short makes every later call fail, so the `Save`
  in those tests returns an error (`ErrUnsafe`, since its cut back fails too) that
  stands for a process that died and returned nothing. Their comments now say so.
- **Replay's snapshot rules.** Three hand-built cases: a snapshot at index 0, one at the
  same index with another term, and one that disagrees with a committed entry. Replay
  checks record by record, so it does not check the order of the entries inside one
  frame; any log it accepts is one that a series of one-entry `Save` calls could have
  written. The test's comment no longer claims more.
- **Comments.** The package comment no longer says a dropped last frame "was never
  acknowledged" as a fact (see the limits below). The comment on frames no longer says
  a stale block can't pass for a frame. The `ErrUnsafe` doc names its three paths. A
  failed new segment is now closed before it is removed, as some systems can't remove an
  open file (no test: the tests run on Linux, which can).

### Limits found

- **A kill between a failed sync and the cut back.** The process dies before it can
  return `ErrUnsafe`, so no marker is written. The restarted process reads the log
  through the page cache, where the bytes the failed sync did not write still are,
  marked as written; `Open`'s own sync may then report success, so it returns them as
  durable although the disk does not hold them. The boot-ID marker the Raft node writes
  (see "2026-12-22: my answers to the open questions") can't cover this window. A
  possible later fix: `Open` reads the log with `O_DIRECT`, which reads from the disk
  rather than the page cache, so the unwritten bytes would look like a torn write and be
  dropped. Not built or measured: `O_DIRECT` needs aligned buffers, reading the whole
  log uncached costs time at start, and some file systems (tmpfs among them) refuse it
  (anticipated, not yet encountered).
- **Segment numbers are used again.** After a failed `Compact` or a failed new segment,
  the next segment takes the same number. A stale block of the earlier file, at a
  matching offset, would then pass for a frame. That needs a file system that shows a
  file's old blocks after a crash; ext4 in its default mode and xfs are documented not
  to do this. A random number per file in the header would close it; not done.
- **The last frame.** Damage to the last frame of the last segment is still dropped as
  a torn write, as "The limits of that rule" above says.

### How it is checked

14 planted faults, each run on a clean copy of commit `025a2cf`, and each caught by its
test (my evidence folder, `evidence/2026-12-22/proofs-wal-review4`):

- either `ErrUnsafe` removed;
- the error after `ErrUnsafe` advising a reopen;
- `ErrUnsafe` returned when the cut back works;
- the lock released at once, not released by `Close`, or not taken on disk;
- each of the three snapshot rules skipped on replay;
- the test disk back in map order;
- and three of the tests' own guards, each shown to fire:
  - the create test's loop stopped at 10 calls;
  - the compaction test with one frame per base segment;
  - the inner frame moved by one byte.

Three more faults, for the lock tests, in four runs on a clean copy of commit `85e5f7e`,
each caught (`evidence/2026-12-22/proofs-wal-lock`): no `flock` taken (run against the
same-process test and against the other-process test); a shared lock instead of an
exclusive one; and a lock that `Close` does not release.

The pull request's own review then found only nits, and these changed: `Close` keeps an
earlier error, so `ErrUnsafe` stays the answer after it; the advice not to reopen is
checked by its words, the one check that reads them; the tests that are killed in a
`Save` check that it returned `ErrUnsafe`; a snapshot of term 0 is refused on replay;
a killed process's Log, closed late, must not release the new holder's lock; a Log whose
write failed must still release its lock at `Close`; `Open`'s doc says to close a Log
before opening it again; and the lock's comment says what to expect on NFS.

Two of the snapshot faults (index 0, and the same index with another term) were caught
only through the message: with the rule skipped, another rule still refused the log.
The whole package's tests pass with the race detector, and lint finds nothing.

