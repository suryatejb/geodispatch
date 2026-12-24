## 2026-12-23: a write waiting on a replica that installs a snapshot

An AI tool wrote this, and I have not reviewed it.

The failure test (PR #21) failed in CI's race job, and in the same way on my laptop
under `-race` with the test held to 2 CPUs: the lagging replica's write timed out again
and again. The cause is in `internal/raftnode`. A replica answers a proposal of its own
when it applies the proposal's entry. A follower that installs a snapshot from the
leader never applies the entries inside the snapshot one by one, so a proposal whose
entry is in it was never answered, and its caller waited until it gave up. Only a change
of leader or term ended such waits before. Under `-race`, the restarted replica of the
failure test kept falling behind the leader's compacted log and installing snapshots,
4 within 3 s of its restart in one run, so its writes kept ending at their deadlines.

### The fix

When a replica installs a snapshot, every proposal it still waits on gets the new error
`ErrCoveredBySnapshot`. (Raft hands no committed entries in the same batch as a
snapshot, so none of them could have been answered there.) Its outcome is unknown, as
with `ErrOutcomeUnknown`: the entry may be in the snapshot, or may come later, or never.
The caller sends the same command again: an assign or a complete with its idempotency
key gets the first result if there was one, and an update finds the first applied
(STALE_SEQ) if it was. The service sends the error as UNAVAILABLE, the code that says
to retry. It is a separate error from `ErrOutcomeUnknown` because that one means the
leader or the term changed. Over gRPC both are UNAVAILABLE with the error's text as the
message, so a client that counts leader changes must match the text of
`ErrOutcomeUnknown` and not only the code. A proposal waiting through an install that also changes the term gets the new
error; either says the outcome is unknown.

### How it is checked

`TestAProposalCoveredByASnapshotIsAnswered` holds back one follower: it still gets the
leader's heartbeats, so it keeps its leader and term, but no entries and no snapshots.
Two commands of its own, an update and an assign with an idempotency key, are forwarded
to the leader and committed by the other two replicas. After 100 more updates the
leader's latest snapshot is past both, and its log is compacted. Then the follower is
let go: it must install a snapshot, and both its waiting commands must get
`ErrCoveredBySnapshot` within 10 s. Sent again, the update must find the first applied
(STALE_SEQ), and the assign must get its first assignment back, marked as retried, with
the vehicle assigned once, by that key, on every replica. The test also fails if the
follower moved, or a command was answered, while it was held back. `TestErrorsMapToCodes`
checks the code the service sends. Known-bad inputs, each planted in a clean copy: no
answer on an install (the test's 10 s pass), the wrong error, no mapping (the service
sends INTERNAL), the hold that holds nothing back, an answer on every batch of a
replica that is not the leader and not only on an install, the install not counted,
updates that do not refuse a repeated sequence number, and an assign sent again whose
key is not looked up.

A risk the fix does not remove: a replica that keeps installing snapshots, as the
failure test's did under `-race` with 5 entries kept, now answers each write through it
at once as unknown, and a client that sends it again at once adds another entry to the
log. That is a fast retry instead of a long wait; why the replica keeps falling behind is
a matter of how many entries the leader keeps (5,000 by default).

