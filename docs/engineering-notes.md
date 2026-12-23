# Engineering notes

My dated working notebook: measurements, experiments, dead ends, and how each number was
produced. Output is copied from saved runs and shortened only where it says so.

Raw output stays outside the repository, in a local evidence folder, one subfolder per
day: `evidence/<date>/<file>` below means that folder. It is not published, so every entry
also says how the run was made and can be repeated.

## Entries

Each dated entry is a file of its own in [notes/](notes/), one per pull request or
session, listed here oldest first. Until 2026-12-23 they were sections of this file; they
were moved word for word, with only relative links adjusted for the folder. A pull
request adds only its own file; each session's dated entry brings this list up to date,
so that pull requests open at the same time do not all change the same lines. In the
entries, as above, `evidence/<date>/<file>` means a file in that local evidence folder.

- 2026-12-20: [Phase 0, foundations](notes/2026-12-20-phase-0-foundations.md)
- 2026-12-20: [Phase 0, the spatial index](notes/2026-12-20-phase-0-the-spatial-index.md)
- 2026-12-20: [Phase 0, the server](notes/2026-12-20-phase-0-the-server.md)
- 2026-12-20: [end of session](notes/2026-12-20-end-of-session.md)
- 2026-12-20: [Phase 0, the load generator](notes/2026-12-20-phase-0-the-load-generator.md)
- 2026-12-20: [end of the load-generator session](notes/2026-12-20-end-of-the-load-generator-session.md)
- 2026-12-21: [decided before the baseline](notes/2026-12-21-decided-before-the-baseline.md)
- 2026-12-21: [random arrivals, and the server's own times](notes/2026-12-21-random-arrivals-and-the-server-s-own-times.md)
- 2026-12-21: [does the server's timer see lock waits?](notes/2026-12-21-does-the-server-s-timer-see-lock-waits.md)
- 2026-12-22: [foundations, changes after an automated review](notes/2026-12-22-foundations-changes-after-an-automated-review.md)
- 2026-12-22: [the index, changes after an automated review](notes/2026-12-22-the-index-changes-after-an-automated-review.md)
- 2026-12-22: [the server, changes after an automated review](notes/2026-12-22-the-server-changes-after-an-automated-review.md)
- 2026-12-22: [the load generator, changes after an automated review](notes/2026-12-22-the-load-generator-changes-after-an-automated-review.md)
- 2026-12-22: [the baseline, decided before the runs](notes/2026-12-22-the-baseline-decided-before-the-runs.md)
- 2026-12-22: [the baseline, results](notes/2026-12-22-the-baseline-results.md)
- 2026-12-22: [Phase 1, the assignment state machine](notes/2026-12-22-phase-1-the-assignment-state-machine.md)
- 2026-12-22: [Phase 1, the write-ahead log](notes/2026-12-22-phase-1-the-write-ahead-log.md)
- 2026-12-22: [where Phase 1 stands](notes/2026-12-22-where-phase-1-stands.md)
- 2026-12-22: [my answers to the open questions](notes/2026-12-22-my-answers-to-the-open-questions.md)
- 2026-12-22: [the log, changes after a fourth review](notes/2026-12-22-the-log-changes-after-a-fourth-review.md)
- 2026-12-22: [the log, one error for each rule](notes/2026-12-22-the-log-one-error-for-each-rule.md)
- 2026-12-22: [the Raft node, part 1: the boot-ID marker](notes/2026-12-22-the-raft-node-part-1-the-boot-id-marker.md)
- 2026-12-22: [the Raft node, part 2: the log as etcd Raft's storage](notes/2026-12-22-the-raft-node-part-2-the-log-as-etcd-raft-s-storage.md)
- 2026-12-22: [the Raft node, part 3: the replica's loop, and a transport with faults](notes/2026-12-22-the-raft-node-part-3-the-replica-s-loop-and-a-transport-with-faults.md)
- 2026-12-22: [the Raft node, part 4: the gRPC transport and `cmd/assignd`](notes/2026-12-22-the-raft-node-part-4-the-grpc-transport-and-cmd-assignd.md)
- 2026-12-22: [the Raft node, part 5: snapshots and compaction](notes/2026-12-22-the-raft-node-part-5-snapshots-and-compaction.md)
- 2026-12-22: [where Phase 1 stands, evening](notes/2026-12-22-where-phase-1-stands-evening.md)
- 2026-12-23: [the replicas' service in a .proto file](notes/2026-12-23-the-replicas-service-in-a-proto-file.md)
- 2026-12-23: [a check that commits use my noreply address](notes/2026-12-23-a-check-that-commits-use-my-noreply-address.md)
- 2026-12-23: [loopback addresses only, until TLS](notes/2026-12-23-loopback-addresses-only-until-tls.md)
- 2026-12-23: [where Phase 1 stands, night](notes/2026-12-23-where-phase-1-stands-night.md)
- 2026-12-23: [a write waiting on a replica that installs a snapshot](notes/2026-12-23-a-write-waiting-on-a-replica-that-installs-a-snapshot.md)
- 2026-12-23: [the Porcupine check](notes/2026-12-23-the-porcupine-check.md)
- 2026-12-23: [replica test ports below the ephemeral range](notes/2026-12-23-replica-test-ports-below-the-ephemeral-range.md)
- 2026-12-23: [where Phase 1 stands, day](notes/2026-12-23-where-phase-1-stands-day.md)
- 2026-12-23: [the lagging-snapshot test's 101 commands](notes/2026-12-23-the-lagging-snapshot-test-s-101-commands.md)
- 2026-12-23: [an assignment load generator](notes/2026-12-23-an-assignment-load-generator.md)
- 2026-12-23: [the TLA+ model of the assign protocol](notes/2026-12-23-the-tla-model-of-the-assign-protocol.md)
- 2026-12-23: [where Phase 1 stands, evening](notes/2026-12-23-where-phase-1-stands-evening.md)
