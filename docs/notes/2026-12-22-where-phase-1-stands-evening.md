## 2026-12-22: where Phase 1 stands, evening

An AI tool did this evening's work while I was away, and merged what it merged after
automated review, without my review. Nothing below has been reviewed by me.

Merged into main since "where Phase 1 stands": my answers to the open questions (#9),
the log's fourth-review fixes (#10), a test that a rider may hold several assignments
(#11), one error for each log rule with the record-level damage tests (#12), the
boot-ID marker that keeps a replica closed after a failed write (#13, part 1), the log
as etcd Raft's storage with the explicit "new replica" rule for a missing log (#14,
part 2), and the replica's loop with a fault-injecting transport (#15, part 3).

Open, not merged:

- **#16, part 4: three replicas as processes** (`cmd/assignd`, the gRPC transport and
  the assignment API). Ten independent reviews; none found a way for `wal.ErrUnsafe` to
  exit without the marker. The last planted-fault run caught 60 of 61 faults; the test
  that missed one was changed afterwards, and the run that shows it catching that fault
  has not been made. Until it is, the merge gate is not met.
- **#17, part 5: snapshots and compaction**, a draft. Its tests pass, but its planted
  faults, race run and independent review are still to do.

Not started: the failure test, the Porcupine check, the TLA+ model and the Phase 1
measurements. The outline's section 2 targets still wait for my approval.

