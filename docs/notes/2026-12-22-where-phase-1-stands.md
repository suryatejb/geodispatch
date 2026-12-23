## 2026-12-22: where Phase 1 stands

Phase 0 is not done under its own "done when": the section 2 targets proposed in
"2026-12-22: the baseline, results" still wait for my approval, and until then the
outline's section 2 is unchanged. Phase 1 work went ahead before that.

Two parts of Phase 1 are merged. An AI tool wrote both, and an AI tool merged each after
automated review, without my review:

- **The assignment state machine** (`internal/assign`): conditional assign on an
  expected version, idempotency keys whose retries return the original result, fencing
  tokens, and snapshots with a format version. Its property tests, fuzzing and planted
  faults are in "2026-12-22: Phase 1, the assignment state machine" and in its pull
  request. The outline says this code is written by hand, so keeping it means changing
  the outline's authorship rule (section 12); whether it stays, or is rewritten by hand,
  is my decision for later.
- **The replica's write-ahead log** (`internal/raftnode/wal`): entries, hard state,
  snapshot files and compaction on disk, with its crash tests, fuzzing and planted
  faults in "2026-12-22: Phase 1, the write-ahead log" and in its pull request.

Not started, in the outline's order:

- **The Raft node:** etcd Raft (`go.etcd.io/raft/v3`) on the log, a gRPC transport,
  three replicas and `cmd/assignd`, including taking the state machine's snapshots,
  sending and installing them, and compacting the log. It must do what the sections
  "What the Raft node must do with it" under "2026-12-22: Phase 1, the assignment state
  machine" and "2026-12-22: Phase 1, the write-ahead log" say. It also has these items
  from the log's reviews:
  - required in its pull request (decided on 2026-12-22: see "2026-12-22: my answers to
    the open questions"): the boot-ID marker that keeps the log closed after `ErrUnsafe`
    until the machine restarts, with a test of each path; and tests of the five
    record-level damage cases (a short entry, a snapshot record of the wrong size, a
    base flag above 1, each framing error, logs of several hand-built segments), which
    were written ahead of it: see "2026-12-22: the log, one error for each rule";
  - that the log's directory is on a local disk, and not the root of a volume, where
    `lost+found` would make `Open` refuse it;
  - the cluster configuration kept inside the snapshot's data.
- **The Phase 1 measurements:** commit latency with and without batching, assignments
  per second, and snapshot time, with the size at which to take a snapshot and compact.
- **The failure test:** an assign load generator and a history recorder (`check/`); kill
  the leader under load, measure write unavailability, check that no acknowledged
  assignment is lost, and check that a lagging replica catches up from a snapshot. Its
  known-bad inputs: a run where the leader is never actually killed, and one where the
  replica catches up from the log instead of a snapshot; the test must flag both.
- **The outline's checks (section 7) that this code needs:** Porcupine on the recorded
  histories, with a planted bug that skips the version check, and the TLA+ model of the
  assign protocol, checked with TLC, with a version without the version check.
- **The Phase 1 write-ups:** its sections in `docs/results.md`, and its entries in
  `docs/decisions.md` and `docs/lessons-learned.md` once the results exist.

