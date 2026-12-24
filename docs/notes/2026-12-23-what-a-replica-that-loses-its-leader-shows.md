## 2026-12-23: what a replica that loses its leader shows

An AI tool wrote this, and I have not reviewed it.

On CI, the failure test failed with the lagging replica's write dropped 164 times in
20 s, "proposal dropped (no leader?)", after it had installed its snapshot. Raft drops
a proposal on a replica that knows no leader: one that is a candidate, or a
pre-candidate, or that has not yet heard from a leader in its term. So for 20 s the
lagging replica did not hear from the leader, and the run printed nothing to say why. I
decided that this is a liveness problem first, and asked for the runner to show it:
term and leader changes, elections, dropped proposals with their reasons, and log sync
times. Before anything else is changed, the test has to show them.

The replica already logs each term, each new leader, and each leader that stops being
one. It now also logs:

- a log write and sync (one Ready's) that took longer than a tick;
- a gap of more than two ticks between two ticks, which means Raft's clock fell behind:
  the loop was busy, or the machine was, and the election timeout and the heartbeats
  are counted in ticks;
- a proposal Raft dropped, with the replica's state, the leader it knows and its term.

Each kind is logged at most once a second, and a later line says how many it left out
and the longest of them, so a replica that is starved does not also flood its output.
`assignd -raft-log` adds etcd Raft's own log, each line prefixed `raft <id>:`, which
names every election, vote and pre-vote, and why a proposal was dropped. It is off by
default. The failure test starts its replicas with it, and when it fails it prints the
last 400 lines each replica wrote since its last start.

- `TestSlowSyncsAndLateTicksAreLogged`: with every log sync 5 ticks slower for 2.5 s of
  updates, each replica logs both kinds, at most once a second (the first, then one a
  second), and some line says how many it left out.
- `TestADroppedProposalIsLogged`: a leader left alone steps down (CheckQuorum); 20
  proposals on it are dropped, and give one line (two at most) naming its state,
  leader 0, and its term.
- `TestRaftLogIsWrittenOnlyWhenAsked`: the replica started with `-raft-log` writes
  Raft's own lines and status lines, and the two without it do not. A status line must
  show the link to the leader up (READY) with messages both ways, and both links if that
  replica leads. A follower sends nothing to the other follower outside an election, so
  the first version, which wanted both links used whoever led, failed once in a local
  run under the race detector. It did not print the line it saw, so the reason is
  inferred: another replica won the election. The test now prints the last status line
  when it fails.
- Planted faults, each run three times from a clean clone, are in the pull request's
  description.

The next CI failure, on this branch (GitHub Actions run 51401152202, under the race
detector), printed these lines. What follows is what they show; the cause, found with
the status lines of the run after it, is in "The cause" below.

- On every replica, the late-tick lines gave gaps of 200 to 680 ms between ticks
  through most of the run, against a 20 ms tick (each line is one gap, with the longest
  of those it left out, so they show that such gaps kept coming, not every gap), and the
  leader's syncs took up to 52 ms. Raft counts its election timeout and heartbeats in
  ticks, so a starved replica's clock slows down with it.
- The lagging replica restarted, installed a snapshot (its sync took 167 ms, and its
  loop then had a 2.36 s gap between two ticks), and 13 s later installed a second one:
  it had fallen behind the leader's compacted log again. In between, its write kept
  ending with an unknown outcome, 143 times.
- From 0.36 s after the second install until the test gave up, 7 s later, it was a
  pre-candidate, asking for pre-votes every 360 ms, and dropped every proposal. Neither
  other replica logged one of those pre-votes. 17 s earlier, just after its restart,
  both had logged each pre-vote it sent ("ignored MsgPreVote ... lease is not expired"),
  so they log one when it arrives. It heard nothing from the leader either. And neither
  other replica logged anything at all from about a second before the second install
  on: not even a late tick, though each had logged one about every second until then.
- So either the links to and from the lagging replica stopped carrying messages, or the
  other two replicas stopped, or they became idle and their ticks came on time. These
  lines can't tell which.
- They also showed a fault in the new lines: the dropped-proposal line printed the term
  as an address, because the hard state's fields are pointers (proto2). It now prints
  the term, and the test checks it against the replica's.

To tell those apart, `-raft-log` now also makes each replica log a status line once a
second: its leader, term, commit and applied index and its proposals waiting, or that
its loop did not answer within a second; the messages waiting for its loop and those
dropped for want of room; and, for each peer, the messages received from it, the gRPC
connection's state, and the messages queued for it, dropped from a full queue and sent,
with the streams that broke. The failure test reports these lines, and Raft's lines on
the votes each replica was asked for and how it answered, and now keeps the last 400
such lines of each start of each replica rather than the first 200, since a failure is at
the end.

- `TestStatusLine`: the line's format, with and without an answer from the loop.
- `TestGRPCTransportReportsItsLinks` and `TestGRPCTransportSendNeverBlocks`: a link up
  and carrying what was sent, then broken once the peer is gone; a peer that can't be
  reached, with what did not fit in the queue counted as lost.
- `TestAStuckLoopIsReported`: a replica whose loop is held in a 2 s sync does not
  answer a status read within 200 ms, and of 5,000 messages handed to it, what did not
  fit counts as dropped.


### The cause: the test's own limit killed two replicas

The next run with the status lines (GitHub Actions run 51410154257, on a707793) failed
differently: when the failure test went to kill the third replica, it had already
exited ("os: process already finished"). Its last status line, 0.9 s before it went
silent, showed it healthy: following leader 2 at term 2, commit rising, both links
READY. It went silent 59.9 s after it started. The test helper starts each replica with
a one-minute timeout (`exec.CommandContext`), which kills the process at the minute,
and this run took 62 s under the race detector, 40 s of it waiting with the lagging
replica stopped until 2,004 writes were answered.

The failure before (run 51401152202) fits the same cause. The two replicas that never
restarted started at the same moment; their last lines came 0.9 s and 0.1 s before the
minute was up, and nothing after. The lagging replica had restarted later, so it
outlived them. Everything listed above follows: alone, it was a pre-candidate for good,
its pre-votes reached no one, and it dropped every proposal. This is inferred from the
timing, which matches to the second; that run had no status lines.

So these two failures were not a liveness failure of the replicas. In run 51410154257
the term stayed 2 and the leader stayed 2 until the kill. Neither run shows a leader
change caused by slow syncs, so I changed no Raft timeout and added no retry. The AI tool
read both CI logs and took the timings above from them.

What stays open: the counts in a status line are totals since the process started. The
leader's 807 broken streams to the lagging replica fit the 40 s it was down, with a new
try every 50 ms. The 183 messages dropped from that link's full queue I have not worked
out; that they too come from those 40 s is a guess. But every replica's loop fell
behind its 20 ms tick by hundreds of milliseconds again and again, the lagging
replica's loop stopped for 2.36 s after an install, and the leader's inbox held up to
1,475 of its 4,096 places. If an inbox fills, `Step` drops
messages, heartbeat answers among them, and with CheckQuorum a leader that hears from
no majority steps down. Neither run shows that happening, and I have not explained the
stalls. They are the next thing to look at if the failure test fails on the runner
again, and the status lines now give each replica's inbox each second to see it.

The fix is in the test helper. A replica may now run for 5 minutes, longer than any
test takes. A replica process killed by that limit fails the test in its cleanup,
saying so and how long it ran, whatever else failed first and even if the replica was
started again since; and a kill that finds it already gone says so too. Every kill in
the replica tests now says how the replica had ended, if it had.

The review of these changes found that the report lost the killed leader's account
before the kill: each start of a replica began a new output, and the report read only
the last. It now covers every start, each line labelled with its start. A status read
of a replica whose loop is stuck gives up while handing the request over; the second
wait, for the answer, could never time out, since a loop that takes the request answers
at once, so it is gone.

- `TestAReplicaPastItsLimitIsRecorded`: a replica given a 2 s limit is killed within
  15 s, the kill is recorded as the limit's with how long the process ran (between 2 and
  10 s), and a failed kill would say so.
- `TestTheReportCoversEveryStart`: the report has the reported lines of each start, the
  last 400 of each, in order.
