## 2026-12-23: proposals batched into one Ready

An AI tool wrote this, and I have not reviewed it.

Until now the replica took one proposal at a time: its loop received a proposal, handed
it to Raft, and then handled every Ready, so each proposal had a Ready of its own, and a
log write and sync of its own. Now, after taking a proposal, the loop also takes every
proposal already waiting to be taken, without waiting for more: up to 256 in one take,
and it stops taking once their entries reach 1 MiB (Raft's limit for one message,
`maxSizePerMsg`), so a take's entries can pass 1 MiB by at most the last one taken. The
take goes to Raft as one proposal message with all its entries, and so into the next
Ready, sharing its write and sync. Each proposal is still answered on its own, as
before.

One message, not one for each entry: a leader that is handed the entries one at a
time sends each follower an append message for each, and Raft lets only 256 be in
flight to a follower, so a full take would use them all. Handed together, they go to
each follower in one message (more only past 1 MiB). Raft takes a message's entries
all together or drops them all; a dropped take answers each of its proposals as
dropped, as a single dropped proposal is answered.

I approved a switch for it, on by default: `raftnode.Config.NoBatch`, and the `assignd`
flag `-batch` (default true; `-batch=false` turns batching off). The replica's start
line says which mode its flag asks for, and raftnode writes a line when it starts
saying which mode its Config gave it.

### How it is checked

- `TestProposalsWaitingTogetherShareASync` holds a one-replica group's log sync while 64
  proposals arrive, so that they all wait, then lets it go and counts the syncs. In
  runs the AI tool made under `-race` on my laptop: with batching, 2 to 4 syncs for the
  64; with `NoBatch`, 128 (one for each proposal's entry, one for each commit). The test
  fails with batching above 16, and with `NoBatch` below 64. Each answer must be OK and
  name its own vehicle, and every vehicle must be in the stopped replica's state
  machine. One replica, because a held sync stops the leader's ticks, and in a group of
  three ticking every 10 ms the others elect a new leader.
- `TestATakeIsBounded`: 300 proposals waiting must make a take of exactly 256, and 8
  waiting proposals with entries over half of 1 MiB must make takes of at most 2, and
  one of 2 (the test fails if no take reaches its bound, so that it can't pass without
  testing it).
- `TestATakeGoesToEachFollowerInOneAppend`, in a group of three ticking every 100 ms (so
  that the leader, held in its sync for 300 ms, stays the leader): 64 proposals that
  waited together reached the two followers in 2 append messages with batching, and in
  128 with `NoBatch`, in a run the AI tool made under `-race`. The test fails with
  batching above 16, and with `NoBatch` below 64; the leader must have stayed the
  leader, and the messages must carry every entry to both followers.
- The waits in these tests are sleeps (300 ms) for the proposals to arrive while the
  sync is held. A sleep too short makes fewer proposals wait together, which can only
  make the batching checks fail, never pass. A test that fails while a sync is held
  releases it at its end, so the replica can stop.
- Both modes for the replicas' tests. `GEODISPATCH_TEST_BATCH=off` makes every test in
  `internal/raftnode` and `cmd/assignd` run its replicas with batching off; any other
  value but empty stops the run, so a misspelt mode can't pass for the default. In
  `cmd/assignd`, a replica process that started must print both its flag's mode and
  raftnode's, each the mode the tests run in, or the test fails. In `internal/raftnode`,
  every test that starts replicas in the tests' mode counts what they did: each take,
  batched or alone, is reported through a hook only tests set, and a take in the other
  mode fails the test. (The three batching tests above each set their own mode, and
  are left out of that count.)
  CI runs both packages a second time in that mode, and `cmd/assignd`'s
  fault-injection tests too (the only replica tests with that tag). The long tests (the `long` tag) start no replicas.
- Planted faults, each run three times from a clean clone, each run having to fail
  with the fault's message: the drain removed;
  `NoBatch` ignored; each batched proposal sent with the first one's command (caught by
  the batching test, and by the Porcupine check, as a history that is not
  linearizable); the flag's default turned off; the flag not passed on to the Config
  (run in the batching-off mode, caught by raftnode's line); the loop batching with
  `NoBatch` set (batching-off mode) and taking each alone without it (both caught by the
  count of what the replicas did); the count bound doubled; the size bound removed; and
  the entries of a take proposed in a message each. In the run the AI tool made on
  258188d, all 11 were caught (evidence `2026-12-23/proofs-batch2`); the run on this
  pull request's final commit is in its description.

### The Porcupine check's kills that hit no call

The first fault runs stopped at their baseline: the Porcupine check failed, linearizable,
with "no try found a replica down: the kills hit no call". It passed when run on its
own (6 of 6 with batching and 6 of 6 on main; evidence `2026-12-23/lin-compare-4254b5a`
and `lin-compare-5405ce0`), and the baseline command passed 3 of 3 on both
(`base-compare-4254b5a`, `base-compare-5405ce0`), so batching was not shown to cause
it. The AI tool wrote a diagnostic copy of the test, logging each failed try's error,
and ran the baseline command with it 12 times on my laptop; it failed twice,
and in both every failed try after the kills began was "the leader changed; the
proposal's outcome is unknown" (`diag-lin-kills-4254b5a`). The six clients all started on the same replica, and a
client moves on only after an error: when a leader is killed, every client is answered
"the leader changed" and takes the next replica, and if that one is not the next to be
killed, the kills can each miss them all.

Starting the clients on different replicas (258188d) was not enough. The AI tool ran
the baseline command 12 times in each mode on that commit (`lin-kills-after-258188d`).
It failed once with batching on, again with "the kills hit no call". That run did not
log the tries, so the reason is inferred, not seen: a client still kept to the replica
it last had a result from, so the clients could drift onto one replica again. It also
failed once with batching off, for another reason: 1.8 s into the test, a replica had
already exited when the first kill was sent, and the test said nothing more. Why that
replica exited is not known. Now each call starts at its client's own replica (client
1 at replica 2, and so on, two clients to each), and moves on only after an error, so
while a replica is down the calls of its two clients find it down first. A kill sent
to a replica that has already exited now fails the test with that replica's output.

The same measurement on aef6d46 (`lin-kills-after-aef6d46`, run by the AI tool) failed
in none of 12 runs in either mode. That is not evidence either way: at 1 failure in
12, 12 runs without one happen about a third of the time. The case for the fix is the
reasoning above, not the count.

With each call starting at its client's own replica, a replica mostly takes the calls
of its own two clients, so the Porcupine check's takes are mostly of 1 or 2 proposals,
not up to 6. It still runs batched takes: the planted fault that sends each batched
proposal with the first one's command is caught by it.

### Not yet checked

- The failure test (pull request #21, not on main) in both modes: the approval was for
  batching with the failure test and the Porcupine check passing in both. Once #21 is
  on main, the CI step above runs it in both, as it is in `cmd/assignd`. Until then this
  pull request stays a draft.
- Why a replica exited on its own, 1.8 s into one run of the Porcupine check with
  batching off (`lin-kills-after-258188d`). The cause was not found; the test now prints
  the replica's output if it happens again.
- How much batching gains under load: that is the Phase 1 measurement, the next pull
  request.

### After merging the failure test and `main` (2027-01-01)

An AI tool made this merge, of the failure test's branch (#21) with `main` up to #57, and
I have not reviewed it. It brought two changes to what this entry describes:

- `main` fixed the same kills that hit no call in its own Porcupine check
  ([its notes](2027-01-01-the-linearizability-run-waits-out-each-election.md), #59): the
  load stays on after each kill for the longest election timeout and twice the worst
stall, and after a
  failed try a call goes to a random other replica, after a random pause. That replaced
  this branch's fix, each call starting at its client's own replica: the two changed the
  same lines, and #59's was reviewed on `main` with its own runs. So the two sections
  above describe this branch before the merge, and what they say about the check's takes
  (mostly of 1 or 2 proposals) is not known for the merged test (not yet measured). The
  planted fault that sends each batched proposal with the first one's command is run
  again on the merged commit. A kill of a replica that has already exited now fails the
  test with its output through the failure test's `failedKill`.
- The failure test logs dropped proposals, at most one line a second. Raft drops a
  proposal message's entries all together, so each proposal of a dropped batch counts as
  one dropped proposal in that line.

Beside them, `geodispatch_server_info` now has a `batch` label, which the Phase 1
summary checks against the mode each run asked for, and `main`'s tests in
`internal/raftnode` that start a replica from a `Config` of their own (two election
tests and the metrics tests) now run in the tests' mode too. This entry moved from the
single engineering notes file to its own, as `main`'s notes now are.

The replica that exited on its own (the second item under "Not yet checked"), and the
same failure in CI's race job on this branch (`TestThreeReplicas`, "os: process already
finished"), were most likely the tests' port choice: a replica's port, taken from the
ephemeral range, could be taken by an outgoing connection before the replica bound it.
`main` changed that
([the test ports' notes](2026-12-23-replica-test-ports-below-the-ephemeral-range.md)),
and the merge brings it here. The cause is still not shown, but a kill of a replica that
has already exited now fails the test with the replica's output, so a recurrence would
show it.
