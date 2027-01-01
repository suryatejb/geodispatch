## 2026-12-23: proposals batched into one Ready

An AI tool wrote this, and I have not reviewed it.

Until now the replica took one proposal at a time: its loop received a proposal, handed
it to Raft, and then handled every Ready, so each proposal had a Ready of its own, and a
log write and sync of its own. Now, after taking a proposal, the loop also takes every
proposal already waiting to be taken, without waiting for more: up to 256 in one take,
and it stops taking once their entries reach 1 MiB (Raft's limit for one message,
`maxSizePerMsg`), so a take's entries can pass 1 MiB by at most the last one taken. The
take goes to Raft as one proposal message with all its entries, except that an entry
that would take that message past 1 MiB goes in a message of its own, after the others:
a follower forwards a proposal message to its leader whole, and the transport carries
a message only as large as one entry of the log's largest size, or 1 MiB of entries,
with room for their fields. Either way the take goes into the next Ready, sharing its
write and sync. Each proposal is still answered on its own, as before.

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
- `TestAFollowerForwardsATakeWithinTheTransportsBound`, in a group of three: 8 proposals
  of 0.4 MiB each wait together at a follower whose log sync is held. Every proposal
  message any replica sends must hold at most 1 MiB of entries, or a single entry, and
  the follower must forward at least one of more than one entry, and make a take of
  three or more, the size at which a take passes 1 MiB (so that it can't pass without
  reaching the split). On the code before this was fixed, the test fails: a message of
  3 entries, 1,258,680 bytes of data. That such a message fits the transport's bound
  (`MaxMessage`) is not tested: it follows from `MaxMessage`, the larger of the entry
  limit and 1 MiB, plus 1 MiB for the messages' own encoding. The test also checks each
  message's encoded size against it, but with entries this small that check can't fail,
  and the in-memory network used in tests enforces no limit.
- `TestATakeWithARefusedProposal`: 15 proposals wait together, one of them over the
  entry limit (lowered for the test). That one is answered `ErrTooBig` and is not left
  waiting; every other is answered with its own vehicle; the take must hold all 15.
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
  every test that starts replicas in the tests' mode and proposes counts what they did:
  each take, batched or alone, is reported through a hook only tests set, and a take in
  the other mode fails the test. (The batching tests above each set their own mode, and
  are left out of that count; so are the two Start tests in `election_test.go`, which
  make no proposal.) CI runs both packages a second time in that mode, and
  `cmd/assignd`'s fault-injection tests too (the only replica tests with that tag); each
  of those two steps first checks that its mode is set. The long tests (the `long` tag)
  start no replicas.
- Planted faults, each run three times from a clean clone, each run having to fail
  with the fault's message. There are 21:
  - the drain removed; `NoBatch` ignored;
  - each batched proposal sent with the first one's command (caught by the batching
    test, and by the Porcupine check, as a history that is not linearizable);
  - the flag's default turned off; the flag not passed on to the Config (run in the
    batching-off mode, caught by raftnode's line);
  - the loop batching with `NoBatch` set (batching-off mode) and taking each alone
    without it (both caught by the count of what the replicas did);
  - the count bound doubled; the size bound removed; the entries of a take proposed in
    a message each;
  - the server info's `batch` label always true; a dropped proposal not logged; a
    dropped take counted once; `main`'s metrics tests started outside the tests' mode;
  - a take's message not split at 1 MiB; the split losing the part before it; a dropped
    take left unanswered; waiting proposals keyed by the take's last sequence number; a
    refused proposal kept in its take; takes of at most two (to be caught by the
    follower test's check that a take reached the split: anticipated, not yet
    encountered, as this fault was added after the trials below).

  The AI tool ran the first 11 on 258188d (all caught; evidence
  `2026-12-23/proofs-batch2`), the first 15 on f8b358c as a trial (all caught), and 6 on
  5cfc0ad as a trial (all caught, `trial-batch5-20270101T1401Z`): the 5 added after the
  last full review, and the fault that sends each batched proposal with the first one's
  command again, as its anchor had changed. The last, takes of at most two, had not been
  run when this entry last changed. The run for the merge gate, of all 21, is made on the
  commit that merges, after this entry's last change, so it is recorded in the pull
  request's description, not here.

### The Porcupine check's kills that hit no call

The first fault runs stopped at their baseline: the Porcupine check failed, linearizable,
with "no try found a replica down: the kills hit no call". It passed when run on its
own (6 of 6 with batching and 6 of 6 on main; evidence `2026-12-23/lin-compare-4254b5a`
and `lin-compare-5405ce0`), and the baseline command passed 3 of 3 on both
(`base-compare-4254b5a`, `base-compare-5405ce0`), so batching was not shown to cause
it. The AI tool wrote a diagnostic copy of the test, logging each failed try's error,
and ran the baseline command with it 12 times on my laptop; it failed twice,
and in both every failed try after the kills began was "the leader changed; the
proposal's outcome is unknown" (`diag-lin-kills-4254b5a`). The six clients all started
on the same replica, and a client moves on only after an error: when a leader is
killed, every client is answered "the leader changed" and takes the next replica, and if
that one is not the next to be killed, the kills can each miss them all.

Starting the clients on different replicas (258188d) was not enough. The AI tool ran
the baseline command 12 times in each mode on that commit (`lin-kills-after-258188d`).
It failed once with batching on, again with "the kills hit no call". That run did not
log the tries, so the reason is inferred, not seen: a client still kept to the replica
it last had a result from, so the clients could drift onto one replica again. It also
failed once with batching off, for another reason: 1.8 s into the test, a replica had
already exited when the first kill was sent, and the test said nothing more. Why that
replica exited is not known. This branch then made each call start at its client's
own replica (client 1 at replica 2, and so on, two clients to each), moving on only
after an error, so that while a replica was down the calls of its two clients found it
down first; and a kill sent to a replica that had already exited failed the test with
that replica's output. (Both were replaced by `main`'s changes in the merge below.)

The same measurement on aef6d46 (`lin-kills-after-aef6d46`, run by the AI tool) failed
in none of 12 runs in either mode. That is not evidence either way: at 1 failure in
12, 12 runs without one happen about a third of the time. The case for the fix is the
reasoning above, not the count.

On this branch before the merge, with each call starting at its client's own replica, a
replica mostly took the calls of its own two clients, so the Porcupine check's takes
were mostly of 1 or 2 proposals, not up to 6. It still ran batched takes: the planted
fault that sends each batched proposal with the first one's command was caught by it.

### Checked since, and not yet checked

- The failure test and the Porcupine check in both modes: the approval was for batching
  with both passing in both modes. Since the failure test (#21) reached `main` and was
  merged in here, CI's race job runs `cmd/assignd`, with both tests, in each mode, on
  every commit; it passed in both on the merge commit 8c300eb (run 53144051197), and the
  pull request's description gives the run on the commit that merges. The AI tool also
  ran `TestThreeReplicas` and the Porcupine check (`TestContendedHistoryIsLinearizable`)
  10 times each in each mode on e96843f: 40 of 40 passed, and no replica exited on its
  own (`batch-repeat-e96843f-20270101T1403Z`). The failure test was not repeated; it
  runs once in each mode in each CI run.
- Why a replica exited on its own, 1.8 s into one run of the Porcupine check with
  batching off (`lin-kills-after-258188d`): not found, and open as
  [#76](https://github.com/suryatejb/geodispatch/issues/76); see the end of this entry.
- How much batching gains under load: that is the Phase 1 measurement, the next pull
  request.

### After merging the failure test and `main` (2027-01-01)

An AI tool made this merge, of the failure test's branch (#21) with `main` up to #57, and
I have not reviewed it. It brought two changes to what this entry describes:

- `main` fixed the same kills that hit no call in its own Porcupine check
  ([its notes](2027-01-01-the-linearizability-run-waits-out-each-election.md), #59): the
  load stays on after each kill for the longest election timeout and twice the worst
  stall, and after a failed try a call goes to a random other replica, after a random
  pause. That replaced this branch's fix, each call starting at its client's own
  replica: the two changed the same lines, and #59's was reviewed on `main` with its own
  runs. So the two sections above describe this branch before the merge, and what they
  say about the check's takes (mostly of 1 or 2 proposals) is not known for the merged
  test (not yet measured). The AI tool ran the planted fault that sends each batched
  proposal with the first one's command against the merged Porcupine check too: the
  trial on f8b358c caught it, and it is one of the 21 the gate runs.
  A kill of a replica that has already exited now fails the test with its output
  through the failure test's `failedKill`.
- The failure test logs dropped proposals, at most one line a second. Raft drops a
  proposal message's entries all together, so each proposal of a dropped batch counts as
  one dropped proposal in that line.

Beside them, `geodispatch_server_info` now has a `batch` label, which the Phase 1
summary checks against the mode each run asked for, and `main`'s tests in
`internal/raftnode` that start a replica from a `Config` of their own (two election
tests and the metrics tests) now run in the tests' mode too. This entry moved from the
single engineering notes file to its own, as `main`'s notes now are.

The replica that exited on its own (the second item under "Checked since, and not yet
checked"), and the same failure in CI's race job on this branch (`TestThreeReplicas`,
"os: process already finished"), were most likely the tests' port choice: a replica's
port, taken from the ephemeral range, could be taken by an outgoing connection before the
replica bound it. `main` changed that
([the test ports' notes](2026-12-23-replica-test-ports-below-the-ephemeral-range.md)),
and the merge brings it here. The cause is still not shown, but a kill of a replica that
has already exited now fails the test with the replica's output, so a recurrence would
show it.
