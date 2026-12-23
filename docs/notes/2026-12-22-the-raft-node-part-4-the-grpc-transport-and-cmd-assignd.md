## 2026-12-22: the Raft node, part 4: the gRPC transport and `cmd/assignd`

The fourth part runs replicas as processes. Replicas send each other Raft's messages
over gRPC. Each replica is one `assignd` process that serves `AssignmentService` to
clients. It checks the boot-ID marker before it opens its log, and exits through the
marker when the log returns `wal.ErrUnsafe`. An AI tool wrote it
(`internal/raftnode/grpctransport.go`, `cmd/assignd`,
`api/geodispatch/v1/assignment.proto`), and I have not reviewed it.

### How it works

- **`AssignmentService`** (`api/geodispatch/v1/assignment.proto`) has four calls:
  `UpdateVehicle`, `Assign`, `Renew` and `Complete`.
  - Each call is one command proposed to the group, answered with the result of
    applying it on the replica that took the call.
  - Business refusals come back as a result code: `CONFLICT`, `STALE_SEQ` and the
    others. A request whose vehicle status is `UNSPECIFIED` is refused as `INVALID`.
  - The replica's own errors come back as gRPC codes.
    - `UNAVAILABLE` covers no leader, an unknown outcome and a stopped replica.
    - `DEADLINE_EXCEEDED` and `CANCELED` cover a call that ran out of time or was
      cancelled.
    - All three mean "retry the same request". `INVALID_ARGUMENT` (a command too big
      for the log) and `INTERNAL` (anything else) do not.
  - An `Assign` or `Complete` retried with the same idempotency key returns the first
    result.
- **The transport between replicas** is a gRPC service internal to a group,
  `geodispatch.raftnode.v1.Raft/Send`.
  - It is declared by hand in `grpctransport.go`, with etcd Raft's own message type,
    and not in `api/`: it is no client's API, and `buf`'s breaking-change rules
    should not hold it to one.
  - Each peer has a queue of 1,024 messages and one client stream. After a stream
    fails, a new one is opened 50 ms later. gRPC retries the connection itself, with a
    backoff from 50 ms up to at most 1 s apart.
  - Both sides send keepalives (every 10 s, 5 s to answer), so a stream to a peer
    that vanished without closing it ends.
  - A message may be up to `MaxMessage`: the log's largest entry (or Raft's batch
    limit, if that were larger) plus 1 MiB. Raft batches entries in a message while
    they fit in its batch limit of 1 MiB, and always sends at least one: a message's
    entries hold at most the larger of one entry and 1 MiB. gRPC's default of 4 MiB
    would refuse a large entry at every try.
  - `Send` copies each message and never blocks: when a peer's queue is full, the
    message is dropped as a lost message would be. The queues hold at most 1,024
    messages per peer, each at most `MaxMessage`.
  - A receiver drops a message addressed to another replica.
- **`assignd`** starts in this order:
  1. It reads its flags: `-id`, `-peers` (no default), `-listen` (default
     `127.0.0.1:50061`), `-data`, `-tmpfs-dir` (default `/dev/shm/geodispatch`),
     `-new`, `-tick` and `-expire-every`. It checks that `-id` is one of `-peers`,
     that each peer is `id=host:port` with a host (an empty one would listen on every
     interface without saying so; the unspecified address says it) and a port number, that
     `-listen` is the same, and that `-data` is absolute. Nothing checks
     that the addresses are on 127.0.0.1: the tests pass only 127.0.0.1 addresses.
  2. It follows any symbolic links in the log directory's path, then refuses it if it
     is not on a local disk, or if it is the root of a file system (a different device
     from its parent, or the same directory). Not a local disk means, by statfs's magic
     number: a memory file system (tmpfs, ramfs), whose files no power cut leaves; a
     network one (NFS, SMB, CIFS, SMB2, 9P, Ceph, AFS, kAFS, Lustre, Coda); a
     shared-disk cluster or parallel one (OCFS2, GFS2, GPFS, OrangeFS, BeeGFS); or a
     user-space or hypervisor-shared one (FUSE, which virtiofs also reports; vboxsf). The state directory, which holds the rules file and the marker's
     copy on disk, must be on a local disk too. A file system not in that list (ext4,
     XFS, btrfs, overlay, among others) is accepted. The
     second also refuses, conservatively, a directory bind-mounted from another file
     system and a btrfs subvolume; a bind mount within one file system is accepted.
  3. It refuses a relative `-tmpfs-dir`, makes that directory, reads the boot ID and
     runs the marker's `Check`, which refuses a tmpfs directory not on a tmpfs, and
     keeps the marker's lock until exit.
  4. It starts the replica, then serves Raft's messages on its peer address and the
     API on `-listen`.

  It exits with status 0 after SIGINT or SIGTERM and with 1 for any other failure, a
  bad flag included, except that a replica whose log failed unsafely
  (`wal.ErrUnsafe`, from `Start`, from the running replica or from closing its log)
  always exits through the marker, with status 3 (`bootmark.ExitStatus`).
  - Status 3 is used by nothing else: the flag package exits with 2 for a bad flag
    (here, 1) and Go's runtime with 2 after a panic.
  - Once the replica's main loop ends, whatever ended it, a failure already known is
    sent to the marker first, before the servers are stopped or the log closed,
    which could hang on a failed disk.
  - Every other exit after `Start` goes through `stopReplica`, which checks the
    replica's error before stopping it and again after, so a signal that arrives at
    the same moment as the failure cannot hide it. A replica that failed for another
    reason exits with 1, even if a signal came at the same moment.

### Decisions the AI tool made, for me to confirm

- **The internal transport is declared by hand**, not in `api/`, for the reason above.
- **One request and one response type per call**, each response holding an
  `AssignmentResult`, as `buf`'s standard lint asks.
- **The tests run replicas as processes by re-running the test binary.** This needs
  no separate build step, and a `-race` test run instruments the replicas too.
- **The marker's tmpfs directory defaults to `/dev/shm/geodispatch`.** On Kubernetes it
  will be a directory of the host's `/run`.
- **The transport has no TLS yet.** Here every address is 127.0.0.1; TLS between
  replicas comes before any deployment off one machine.
- **`MaxMessage`, the backoff (50 ms to 1 s) and the keepalives (10 s, 5 s)** are
  chosen to suit a group on one network; none is measured yet.

### How it is checked

- `TestThreeReplicas` runs three `assignd` processes on 127.0.0.1, each with a
  1-minute timeout and killed if the test dies.
  1. It makes an update and an assignment through replica 2.
  2. It kills replica 1 (SIGKILL), whichever replica led, and makes another update.
  3. It kills replicas 2 and 3 too, so every replica has crashed, and restarts all
     three from their logs.
  4. It retries the assignment through replica 1 with the same key: it gets the
     first assignment back, marked as retried. It repeats the second update: it is
     refused as `STALE_SEQ`, so that update survived the crashes.
  5. SIGTERM then stops all three, each with status 0.

  The replica killed first is whichever is replica 1, leader or not; killing the
  leader under load is the failure test's (Phase 1, a later part).
  SIGKILL ends the process, but keeps what the kernel has not yet written to disk:
  this test does not show that the log syncs. The power-cut test of the replica's
  loop does (`TestAcknowledgedCommandsSurviveAPowerCut`).
- `TestLostLogRefusesTheStart`: a replica started without `-new` and without a log
  exits with 1. `TestBadFlagExitsWith1`: so does one given a flag it does not know.
  `TestBadListenAddressIsRefused`: and one given `-listen :50061`.
  `TestStartRefusesBadArguments`: and one given an `-id` not in `-peers`, a relative
  `-data`, a `-data` on tmpfs (so the process itself runs the directory checks), a
  relative `-tmpfs-dir`, or a `-tmpfs-dir` on a disk (the marker's own check). A start
  refused for `-data` or a relative `-tmpfs-dir` makes nothing; an absolute
  `-tmpfs-dir` not on a tmpfs is made, then refused.
- `TestLogDirOnAVolumeRootIsRefused`: `/`, `/dev/shm` and a symlink to `/dev/shm`
  are refused; a directory inside a volume, one not made yet, and a symlink placed in
  `/dev/shm` that points inside a volume are accepted.
- `TestLogDirNotOnALocalDiskIsRefused`: each of the 19 refused file systems is
  refused by its magic number, and the list holds no other. The test's numbers are a
  second copy, typed from the kernel's headers and the out-of-tree file systems'
  sources: it catches a change to the list, not a number typed wrong in both;
  ext4, XFS, btrfs and overlay are accepted; the test's own
  temporary directory is accepted; the directory checked is the one a link points to;
  a state directory on NFS beside a log on ext4 is refused, as the state directory,
  and a log directory on NFS beside a state directory on ext4, as the log directory.
  The process tests put the replicas' data in a temporary directory on a local disk:
  the test's own, or one under the home directory where `/tmp` is a memory file
  system (as on some Linux distributions); with neither, they fail.
- `TestStopRoutesUnsafeThroughTheMarker`: `stopReplica` sends a failed log to the
  marker for a signal at the moment of the failure (before stopping the replica), for
  a failure as the replica stops, and for one as the log closes, each with status 3;
  a signal beside another failure exits with 1; a plain signal with 0.
- Two tests need the `faultinject` build tag, which CI's fault-injection job uses.
  - `TestFaultInjectionUnsafeLogExitsThroughTheMarker`: the running replica's log
    syncs fail after 8, and so does cutting the failed bytes off. The replica exits
    with 3 and says the marker keeps the log closed; its output shows that the running
    replica failed, and that it wrote the marker before it began to stop its servers
    (`assignd: stopping`, printed just before, is absent). Started again in the
    same boot, it refuses before it opens the log.
  - `TestFaultInjectionUnsafeOpenExitsThroughTheMarker`: a replica whose log fails
    unsafely while `Start` opens it exits with 3 the same way, before it serves, and
    is refused after.
- `TestEveryCodeAndStateIsMapped`: every result code and assignment state of
  `internal/assign` has its own value in the API, none `UNSPECIFIED`.
  `TestErrorsMapToCodes`: each of the replica's errors becomes the gRPC code above.
  `TestUnnamedStatusIsRefused`: an update with the status `UNSPECIFIED`, or a number
  the API does not name, is refused as `INVALID`, and records nothing.
  `TestRequestsMapToCommands`: each of the four calls becomes its command with every
  field of its request (both statuses included). `TestResultMapsEveryField`: a
  result reaches the client with every field, both assignments whole.
- `TestGRPCTransport`: messages reach their replica in order, as they were when sent; a
  message for another replica that reaches this one (another replica given its address
  by mistake) is dropped; after the receiver restarts on the same address, messages
  flow again.
- `TestGRPCTransportSendNeverBlocks`: a burst of 5,000 messages to an unreachable peer
  returns at once. `TestGRPCTransportCarriesTheLargestEntry`: a message holding an
  entry of the log's largest size arrives whole.

### After the first review

An independent review of the first version found 16 points; none was a defect in what
the tests show, but one was a conditional blocker.

1. **A signal at the moment the log failed could hide `ErrUnsafe`** (the blocker): the
   exit after a signal did not check the replica's error. Fixed with the `stop`
   function above.
2. **gRPC's 4 MiB message limit** would refuse a large entry for ever. Fixed with
   `MaxMessage` on both sides, and `TestGRPCTransportCarriesTheLargestEntry`.
3. **The transport never reports an unreachable peer or a snapshot's outcome to
   Raft.** Answered: with no compaction yet, no snapshot is ever sent, and a replica
   that is sent one refuses it (`ErrSnapshot`). Both reports come with the snapshots
   part.
4. **Reconnects had no backoff.** Fixed: gRPC's backoff, 50 ms to 1 s.
5. **No keepalives.** Fixed, on both sides.
6. **The misrouting test never reached the receiver.** Fixed: the test now gives
   replica 3 replica 2's address and waits for two messages before checking.
7. **No test of `ErrUnsafe` from `Start`.** Fixed with
   `TestFaultInjectionUnsafeOpenExitsThroughTheMarker`. Closing the log never syncs,
   so it cannot return `ErrUnsafe` today; `stop` checks it anyway.
8. **The test killed only one replica.** Fixed: it now kills all three.
9. **An `UNSPECIFIED` status.** Answered: `internal/assign` refuses it as `INVALID`
   (after the second review, `TestUnnamedStatusIsRefused` shows it).
10. **Unknown errors and `CANCELED`.** Fixed: unknown errors are `INTERNAL`, not a
    code that says to retry, and the API's comments say which codes mean "retry".
11. **No check that the log is on a local disk and not NFS.** Answered at first as
    not checked; after the second review, checked (see below).
12. **`freeAddr` can race another process for a port.** Answered: a nit; a lost race
    fails the test loudly, it cannot pass wrongly.
13. **A replica could outlive a test that died.** Fixed: replicas get SIGKILL when the
    test process dies.
14. **A replica's exit channel was read through a field that could change.** Fixed.
15. **These notes overstated the reconnects, the flags and the 127.0.0.1 addresses.**
    Fixed here.
16. **How much memory the queues may hold.** Answered: 1,024 messages per peer, each
    at most `MaxMessage`. In practice Raft sends small messages unless it is catching
    up a slow replica, and its own flow control (`MaxInflightMsgs`, 256) bounds that.

### After the second review

A second independent review, of the whole change, found no blocker, 8 points to fix
and 5 nits.

1. **The marker was written last**, after the servers were stopped and the log
   closed: on a failed disk, stopping could hang until a kill, and the restart would
   find no marker. Fixed: written at once.
2. **Status 2 also came from a bad flag**, and comes from a Go panic. Fixed for flags
   (status 1, `TestBadFlagExitsWith1`); after the third review, the marker has its
   own status, 3.
3. **The two fault tests did not show which path failed.** Fixed: the first checks
   that the running replica failed; the second that the replica never served.
4. **The first review's fix had no test.** Fixed: `stopReplica` and
   `TestStopRoutesUnsafeThroughTheMarker`.
5. **`MaxMessage` allowed for one entry, not a batch.** Answered and made explicit:
   a message's entries hold at most the larger of one entry and 1 MiB, and `MaxMessage` now follows
   both limits.
6. **The `UNSPECIFIED` status had no test.** Fixed: `TestUnnamedStatusIsRefused`;
   the state mapping also checks that nothing follows `Expired`.
7. **Links and bind mounts.** Fixed: links are followed first, a link that points
   inside a volume is accepted, and the bind mount wording above is corrected.
8. **"On a local disk" is a Raft-node item, and was not met.** Fixed:
   `TestLogDirNotOnALocalDiskIsRefused`. Snapshots, compaction and the configuration
   inside the snapshot are the next part's items, not this part's.
9. **The misrouting check depends on timing** (nit). Answered: a slow machine can
   only make the check miss a fault, never fail wrongly; the planted fault was caught
   in 3 of 3 runs.
10. **SIGKILL keeps the page cache** (nit). Fixed in the wording above.
11. **The API's retry wording** (nit): fixed, for an `Assign` without a key and for
    `Renew`.
12. **A peer address that does not parse ended its sender silently** (nit): `-peers`
    now checks `host:port`. `Send` copying a message the queue then drops is
    answered: it costs a copy only while a peer is cut off.
13. **`Pdeathsig` follows the thread that started the replica, and `/dev/shm` test
    directories outlive a test binary that is killed** (nits). Answered: an early kill
    fails a test loudly; the directories are removed by every test that ends.

### After the third review

A third independent review found one conditional blocker, 3 points to fix and 8 nits.

1. **No planted-fault evidence for the checks added after the second review** (the
   conditional blocker). Answered: the evidence was being made outside the diff; see
   "Planted faults" below.
2. **The marker was first only when the main loop ended through the replica's
   failure**: a signal that won the race stopped the servers and the replica first.
   Fixed: after the loop, whatever ended it, and in `stopReplica` before `Stop`.
3. **Status 2 still meant both the marker and a panic.** Fixed: status 3.
4. **tmpfs and ramfs were accepted, and some network and cluster file systems were
   missing; the state directory was not checked.** Fixed, as above. A deny list is
   kept rather than an allow list, so that a local file system not named (say, F2FS)
   is not refused.
5. **The batching wording** (nit): fixed above.
6. **A dangling link is taken as not made yet** (nit). Answered: the log's directory
   is then made by following the link, and fails there if the target can't be made.
7. **The directory tests checked only that something refused** (nit): fixed; they
   check which check refused.
8. **A stream to a peer that restarted loses the first message sent into it, and a
   client that can't be made ends silently** (nit). Answered: Raft resends what it
   needs (a lost message is a fault the protocol handles); `-peers` checks the
   addresses that would make the client fail.
9. **`-peers` accepted `:5001`** (nit): fixed.
10. **The API keeps gRPC's 4 MiB limit** (nit): the API's comment now says a request
    over it is refused with `RESOURCE_EXHAUSTED`, not to be retried.
11. **`TestThreeReplicas` can fail wrongly** if an update times out after it was
    applied and its retry gets `STALE_SEQ` (nit). Answered: it can fail on a correct
    replica, never pass on a wrong one; it has not happened in the runs so far.
12. **An `Assign` without a key** (nit). Answered: the state machine already refuses
    it as `INVALID`; the API's comment was wrong and is fixed.

### After the fourth review

A fourth independent review found one conditional blocker, 5 points to fix and 7 nits.

1. **No planted-fault results for the latest checks, and some checks with no planted
   fault** (the conditional blocker). Fixed: faults for the port and space checks,
   ramfs, OCFS2, the directory a link points to, the order of the marker and the
   servers, a failure beside a signal, and `-listen`; the results are under "Planted
   faults" below. One fault the previous run missed (`stop-ignores-replica-error`)
   is now covered by a replica that fails as it stops.
2. **The state directory's check could be skipped unseen.** Fixed: the test puts it
   on a faked NFS beside a log on a faked ext4.
3. **"Did not stop its servers first" was inferred from a line printed only at the
   end.** Fixed: `assignd: stopping` is printed just before the servers stop.
4. **The tests needed `/tmp` on a disk.** Fixed: `diskTempDir`.
5. **virtiofs, OrangeFS and BeeGFS were missing.** Fixed.
6. **Comments still said status 2.** Fixed.
7. **The refusal named the log directory for the state directory** (nit): fixed.
8. **"Every exit goes through `stopReplica`"** (nit): corrected above.
9. **`-listen` was not checked** (nit): fixed. The unspecified address stays allowed, as an
   explicit choice.
10. **`INVALID_ARGUMENT` was not in the API's retry guidance** (nit): fixed.
11. **A signal beside another failure exited with 0** (nit): fixed, 1.
12. **The leader is not killed deterministically** (nit): said above; the failure
    test's.
13. **`/` was no longer refused through the real entry point** (nit): the test checks
    both again.

### After the fifth review

A fifth independent review found no blocker, 3 points to fix and 4 nits; it found no
path where a failed log exits without the marker, with another status, or after
something that could hang.

1. **Most refused file systems had no test.** Fixed: the test lists all 19 by their
   magic numbers and checks the list holds no other.
2. **`Renew`, `Complete`, the offline status and most result fields had no test.**
   Fixed: `TestRequestsMapToCommands`, `TestResultMapsEveryField`.
3. **Some checks had no planted fault** (the close-time failure, the deadline code,
   the state mapping). Fixed: faults for each, and for the new tests.
4. **virtiofs reports FUSE's magic number**, so its own entry matched nothing (nit).
   Fixed: removed; virtiofs is refused as FUSE. (The fourth review's answer was
   wrong on this.)
5. **The notes overstated the state directory's test** (nit): corrected, and the
   test now also puts the log directory alone on NFS.
6. **`/` through the real entry point was checked only for a refusal** (nit): it now
   checks that the root check refused it.
7. **The stop test's description was out of date** (nit): corrected.

### After the sixth review

A sixth independent review found no blocker, 2 points to fix and 2 nits; again no path
where a known `wal.ErrUnsafe` exits without the marker, with another status, or after a
stop.

1. **The process's own refusals (the directory checks, `-id`, a relative `-data`) had
   no process test.** Fixed: `TestStartRefusesBadArguments`, with a planted fault
   for each.
2. **`TestLostLogRefusesTheStart` had no planted fault.** Fixed: a replica started
   as new whatever its flag.
3. **The magic numbers were said to come from `magic.h`** (nit): three come from
   out-of-tree sources and three from the file systems' own headers. Corrected.
4. **A second signal was swallowed** (nit). Changed, then changed back after the
   seventh review: a second signal that killed the process could interrupt the
   marker as it is written, which is worse. A replica whose stop hangs on a failing
   disk is ended with SIGKILL. If the failure was already known, the marker's tmpfs
   copy was written before its disk sync, so the kill leaves it in place for the boot;
   a stop that hangs before the log reported anything leaves no marker.

### After the seventh review

A seventh independent review found no blocker, 2 points to fix and 2 nits.

1. **The second-signal kill could interrupt the marker.** Fixed: reverted (see the
   sixth review's item 4).
2. **Three refusals had test inputs but no planted fault** (a peer given twice, a
   peer ID of 0, a failed log close). Fixed: a fault for each.
3. **A replica started with a relative `-data` ran in the source directory** (nit).
   Fixed: each test process runs in a temporary directory, and the refusal test
   checks that a refused start made nothing in its data directory.
4. **The marker's ID names the replica, not its group** (nit). Answered: Phase 1 has
   one group; with sharding, two groups' replicas could share a node's tmpfs, and
   the ID will carry the shard (in "Not yet").

### After the eighth review

An eighth independent review found no blocker, 2 points to fix and 2 nits, and again no
path where a known `wal.ErrUnsafe` exits without the marker.

1. **The seventh review's answers were filed in another part of these notes.** Moved
   here.
2. **The check that a refused start made nothing had no planted fault.** Fixed: a
   fault that makes the state directory before the checks.
3. **Some assertions had no planted fault** (nit): the result's reason and vehicle
   version now have one. The others (the output lines that show which path failed,
   the marker's cause, the order of messages on one link) are answered: each guards
   a test's own reading of what happened, and the path faults above fail through
   them or beside them.
4. **"A kill leaves the marker" holds only once the failure is known** (nit). Said
   so: a stop that hangs before the log has reported anything leaves no marker,
   because nothing was known to be unsafe.

### After the ninth review

A ninth independent review found no blocker, 2 points to fix and 2 nits, and again no
path where a known `wal.ErrUnsafe` exits without the marker.

1. **`-tmpfs-dir` was not checked here.** Answered and tested: the marker's `Check`
   (package bootmark) refuses a relative tmpfs directory or one not on a tmpfs, with
   its own planted faults in that package. `run` now also refuses a relative one
   before it makes the directory, and `TestStartRefusesBadArguments` covers both at
   the process level.
2. **Some checks had test inputs but no planted fault** (the 16-bit port bound, the
   root check only on a directory that exists, each half of the root test). Fixed: a
   fault for each.
3. **`tmpfsDir` skipped the process tests without `/dev/shm`** (nit). Fixed: it
   fails, as `diskTempDir` does.
4. **The package comment said every address defaults to 127.0.0.1** (nit): fixed.

### After the tenth review

A tenth independent review found no blocker, 1 point to fix and 3 nits, and again no
path where a known `wal.ErrUnsafe` exits without the marker.

1. **Two checks had no planted fault of their own** (that a relative `-tmpfs-dir` is
   refused before it is made, and the process-level refusal of a `-tmpfs-dir` on a
   disk). Fixed: a fault that makes the directory before the check, and one that
   turns off the marker's tmpfs check, each run against the process test.
2. **An absolute `-tmpfs-dir` not on a tmpfs is made before it is refused** (nit).
   Answered: said so above; the marker's `Check` makes it to look at it.
3. **The refusal test's comment** (nit): updated.
4. **The start-up order left out the tmpfs directory** (nit): added.

The planted-fault run on c2d5757 caught 60 of 61 faults. The miss was a volume-root
check that compares only inodes: `/dev/shm` and its parent `/dev` both have inode 1, so
that check still refused every root the test named. The test now also names `/proc`,
whose inode (1) differs from its parent `/` (2), so only the device comparison refuses
it. The run that shows this fault, and the two new ones, caught on the new commit has
not been made yet.

### Not yet

- Reporting an unreachable peer and a snapshot's outcome to Raft, with snapshots.
- A snapshot larger than `MaxMessage` will need its own streamed transfer.
- TLS between replicas, before any deployment off one machine.
- The shard in the marker's ID, with sharding.

