## 2026-12-23: the replica's own measures

An AI tool wrote this, and I have not reviewed it.

Phase 1 measures commit latency, assignments per second and snapshot time. As in
Phase 0, the server's own times decide, so the replica now measures them itself,
before any load is run against it (that is the next pull request).

- `raftnode.Config.OnCommitted` is told, for each proposal answered with a result, how
  long it took from `Propose`'s call to the result: the wait to be taken by the
  replica's loop, Raft's commit (a quorum's log writes and syncs) and the apply on this
  replica. A proposal that ends with an error is not reported. It is the commit
  latency as the replica that proposed sees it, apply included.
- `raftnode.Config.OnSnapshot` is told of each snapshot the replica takes (not one it
  installs from the leader): how long it took, from encoding the state machine to
  compacting the log, and its size. The replica also logs each one: "replica N took a
  snapshot at index I: B bytes in D".
- `assignd -metrics <loopback host:port>` serves them at `/metrics`, with each API
  call's time: `geodispatch_rpc_duration_seconds{method,code}` (the name and buckets
  indexd uses, from a gRPC stats handler that times a call from its arrival),
  `geodispatch_commit_duration_seconds`, `geodispatch_snapshot_duration_seconds` and
  `geodispatch_snapshot_bytes`. Empty, the default, serves none. Like the other
  addresses, it must be a loopback IP until TLS is built.
- `assignd -snapshot-every` and `-keep-entries` set raftnode's `SnapshotEvery` and
  `KeepEntries` (0: their defaults, 10,000 and 5,000), so that a test or a measurement
  can make snapshots happen. These two lines are the same as in pull request #21, which
  needs them too.

### How it is checked

- `TestOnCommittedTimesEachAnsweredProposal`: one replica whose log syncs each take at
  least 20 ms. Each of 20 proposals must be reported once, at 20 ms or more (a time
  taken after the commit would be shorter), and a proposal to the stopped replica,
  ending with `ErrStopped`, must not be reported. The test logs how many file syncs went
  through the log's file system; in a run the AI tool made under `-race`, each proposal
  took about 42 ms, and it counted 40 syncs for the 20 proposals: two each.
- `TestOnSnapshotReportsEachSnapshotTaken`: one replica snapshotting every 20 entries,
  70 proposals. The snapshots reported must be those logged, one for one, with the
  same size and time, at least 3, and the last at the index the replica's status gives.
- `TestMetricsCountTheReplicasOwnWork`: three replica processes, the first serving its
  metrics, all snapshotting every 20 entries. After a warm-up update through the first
  (so that the group has a leader and the first serves), 30 updates go through it and 5
  through the second, and the first's calls and commits are counted from a read taken
  after the warm-up. gRPC records a call's end after it has sent the response, so a
  client can have its answer before the replica counts the call: the first read waits
  until two reads 50 ms apart agree (within 5 s, or the test fails), and the last until
  the 30 answered OK are counted and two reads 50 ms apart agree (within 5 s; the checks
  below fail otherwise). Both are heuristics: an end recorded more than 50 ms after its
  response is not ruled out. It must count at least 30 `UpdateVehicle` calls answered
  OK, and no more calls than the tries the test sent it (a try the client gave up on can
  still have been answered OK; with no retry, that is exactly 30); at least as many
  commits, and no more than its `UpdateVehicle` calls; the commits' time within the
  calls'; and as many snapshots as its log says (counted before and after the read,
  since the leader's Expire commands keep adding entries), with a size.
- `-metrics` beyond the machine (the unspecified IPv4 address, or a name) is refused
  before the data directory is touched, and `-metrics :port` is refused.
- Planted faults, each run three times from a clean clone, each run having to fail with
  the fault's message: the commit timed from after its result; a proposal ending with an
  error reported; the snapshot hook not called, given a size of 0, or the snapshot not
  logged; a snapshot's time reported other than the one logged; the logged index wrong;
  `assignd` not passing either hook to raftnode; the commit times recorded in
  nanoseconds; the snapshot size not recorded; each call recorded twice; no stats
  handler on the API server; the counts changing on every read of the metrics; the
  method names not known (every call recorded as "other"); and `-metrics` taking the
  name `localhost` for the loopback IP. The check removed altogether is not planted: the
  replica would then listen on every interface for the unspecified-address and `:port`
  cases, and fault runs stay on the loopback address. Their results are in the pull
  request's description.

### What these numbers are not

They are the replica's view: no network between the client and the replica, and, for
a proposal through a follower, the forwarding to the leader is inside the commit time.
They don't include the client's own wait, which the load generator measures.

The commit times leave out every proposal that ended without a result: one that timed
out or was cancelled, was dropped (no leader), lost track of its outcome (the leader
changed, or a snapshot was installed while it waited), was too big, or met the replica
stopping. A drop, a stop or one too big can end at once, but a timeout lasts as long as
its caller's deadline, and a lost outcome can last long too (how long is not measured
here), so under load the commit histogram's tail reads too low, and more so the more of
them there are. The call times do include them, by status code: the `code` label is
`DeadlineExceeded`, `Canceled`, `Unavailable`, `InvalidArgument` or `Internal`, as the
service maps the replica's errors. So a measurement reads the commit times next to the
calls that failed, and a run with failed calls says how many.
