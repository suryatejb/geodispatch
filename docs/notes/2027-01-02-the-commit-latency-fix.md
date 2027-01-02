## 2027-01-02: the slow commits, found and fixed in the replica's loop

An AI tool found the cause, wrote this change and these notes, and ran every test and
trial listed here; the planted faults ran in a trial on the change, and run again on the
commit that merges (the pull request gives that result). I have not reviewed them. The
replica's loop is part of the replication code that the outline says is written by hand;
an AI tool wrote it, and this change to it.

### What was wrong

The Phase 1 measurement found commits of about 0.75 s at the median even at 250 assigns a
second (#90). It is a load cliff, not a fixed cost. Trials through `tools/assigntest.sh`
from `main` at 51ca73f, with the measurement's settings and batching on, in 40 s runs
(trials, not measurements; each under the sleep check, valid; a Python test of the leak
scanner ran on one Windows core meanwhile), gave a commit p50 of 3.6 ms at 50 assigns a
second, 3.0 ms at 150 and 754 ms at 250. Each ride is two commands (the assign and the
complete), so the cliff lies between 300 and 500 commands a second.

A throwaway probe (three replicas in one process over the gRPC transport, not committed)
showed the same cliff at 500 commands a second, and, instrumented, why:
- the leader synced its log about 800 times a second, at 1.16 ms each: about 93% of its
  loop's time;
- proposals were taken 1.2 at a time on average, so batching did little;
- about 350 proposals waited at any time while the applied index stayed within 4 of the
  commit index: the entries were appended at once but committed about 0.7 s later;
- the transport lost no message.

The loop took one event (a proposal, or one message from another replica), then handled
the Ready it made, with its own log write and sync. So the leader synced for each take
and for each acknowledgement that moved its commit index: about 800 times a second, as
the probe counted, and its loop saturated. Why the backlog held at a few hundred entries
is likely, not measured: Raft's limit of 256 messages in flight to each follower (taking
the 1.2 proposals a take as the entries of a message, about 300 entries; the probe saw
211 to 443 waiting). At 500 a second, a backlog of that size is the ~0.7 s seen.

### The change

After the event it takes, the loop now steps every Raft message already in its inbox (at
most the inbox's size, 4,096, so that one turn stays bounded: that many messages stepped,
and the Readys they make; a tick can still lose the loop's select to other ready events
for more than one turn) before the Ready, so that they share one log write and sync.
Stepping several messages before a Ready is what etcd's own `raft.Node` does while the
application is busy with the last Ready. Raft's rules for what is made durable before a
message is sent are unchanged, as each Ready is still handled in full (made durable,
then sent, then applied).

The same probe with a trial patch that does this, timing each Propose to its reply (after
the entry is applied; 708 ms at the median before): p50 7.8 ms and p99 16 ms at 500
commands a second (20 s), 7.8 and 14 ms at 1,000, 7.6 and 132 ms at 2,000 (10 s each).
These are probes on one machine, not measurements: the Phase 1 results stand until the
measurement is run again from `main`. The leader's loop still spends most of its time
syncing: at 500 commands a second it synced 12,092 times at 1.53 ms on average, about 92%
of the 20.1 s, against 16,489 times at 1.16 ms, 19.2 s of 20.5 s (93%), before. So it
synced about a quarter less often, each sync carrying more, but for hardly less time. At
1,000 and 2,000 a second it was just as busy (about 92% and 90%), with each sync carrying
more still; at 2,000 the p99 had already risen to 132 ms. How far above 2,000 a second
the loop keeps up was not tried.

### Decisions the AI tool made alone

- **Messages only, not proposals.** Proposals are already taken together (batching). The
  change steps the messages waiting; proposals still come one take per loop turn.
- **The limit is the inbox's size**, so one turn never steps more than could have waited.
- **Batching off is still stepped together.** `NoBatch` turns off only proposal batching:
  the waiting messages are stepped together with it too, so a follower can put several
  proposals' appends, and a leader several forwarded proposals, in one sync either way.
  Numbers measured without batching after this change are not comparable with #90's.

### What proves it

`TestQueuedMessagesShareOneSync` holds one follower's log sync while the leader commits
41 entries one at a time, so that messages (83 to 85 in the runs below, most of them
appends) wait in the follower's inbox, then lets the sync go on and counts the follower's
syncs until it has applied what the leader applied. It must catch up in at most 5. On this
change: 2 syncs, with batching on and off. With the change taken out: 82 or 83, and the
test fails, in both modes. The raftnode and assignd packages' tests pass in both modes.
The test bounds the limit only from below: a limit of 8 fails it (11 syncs), and by those
counts a limit somewhat above 20, or none at all, would likely pass too (not tried). The
test does not check the upper bound, which is there so that one turn, and so how long a
tick waits behind it, stays bounded: with no limit, one turn could step more than the
inbox's size, as the transport keeps filling it while the loop drains it.

Known-bad inputs, planted faults run three times each from a clean copy (in a trial on
the change, and on the commit that merges; the pull request gives the result), each
making the test fail with its count of syncs: the waiting messages not stepped (with
batching on, and off); a limit of 8; and only one more message stepped before each
Ready, in three ways (a limit of 1, stepping stopped after the first, and the call moved
into the Ready loop).

### What it doesn't show

- The numbers here come from probes and trials on one machine, not from the measurement.
- Whether the Phase 1 target is met now: that needs the measurement again from `main`.
- How long one turn with a full inbox takes. The limit counts messages, not bytes: each
  forwarded proposal is at most `maxSizePerMsg`, or one entry, but the size of one turn's
  log write, and so how long the ticks wait for it, is not bounded by bytes, and was not
  measured.
