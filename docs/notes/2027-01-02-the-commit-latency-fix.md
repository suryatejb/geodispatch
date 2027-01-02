## 2027-01-02: the slow commits, found and fixed in the replica's loop

An AI tool found the cause, wrote this change and these notes, and ran every check listed
here; I have not reviewed them. The replica's loop is part of the replication code that
the outline says is written by hand; an AI tool wrote it, and this change to it.

### What was wrong

The Phase 1 measurement found commits of about 0.75 s at the median even at 250 assigns a
second (#90). It is a load cliff, not a fixed cost. Trials through `tools/assigntest.sh`
from `main` at 51ca73f, with the measurement's settings and batching on, in 40 s runs
(trials, not measurements; each under the sleep check, valid), gave a commit p50 of 3.6 ms
at 50 assigns a second, 3.0 ms at 150 and 754 ms at 250. Each ride is two commands (the
assign and the complete), so the cliff lies between 300 and 500 commands a second.

A throwaway probe (three replicas in one process over the gRPC transport, not committed)
showed the same cliff at 500 commands a second, and, instrumented, why:
- the leader synced its log about 800 times a second, at 1.16 ms each: about 93% of its
  loop's time;
- proposals were taken 1.2 at a time on average, so batching did little;
- about 350 proposals waited at any time while the applied index stayed within 4 of the
  commit index: the entries were appended at once but committed about 0.7 s later;
- the transport lost no message.

The loop took one event (a proposal, or one message from another replica), then handled
the Ready it made, with its own log write and sync. So the leader synced once for each
follower's acknowledgement, about a thousand a second at 500 commands a second, and its
loop saturated. Raft's limit of 256 messages in flight to each follower then kept the
backlog at a few hundred entries: at 500 a second, the ~0.7 s seen.

### The change

After the event it takes, the loop now steps every Raft message already in its inbox (at
most the inbox's size, 4,096, so that a steady stream can't hold off the ticks) before
the Ready, so that they share one log write and sync. Stepping several messages before a
Ready is what etcd's own `raft.Node` does while the application is busy with the last
Ready. Raft's rules for what is made durable before a message is sent are unchanged, as
each Ready is still handled in full (made durable, then sent, then applied).

The same probe with a trial patch that does this: p50 7.8 ms and p99 16 ms at 500
commands a second, 7.8 and 14 ms at 1,000, 7.6 and 132 ms at 2,000. These are probes on
one machine, not measurements: the Phase 1 results stand until the measurement is run
again from `main`.

### Decisions the AI tool made alone

- **Messages only, not proposals.** Proposals are already taken together (batching). The
  change steps the messages waiting; proposals still come one take per loop turn.
- **The limit is the inbox's size**, so one turn never steps more than could have waited.

### What proves it

`TestQueuedMessagesShareOneSync` holds one follower's log sync while the leader commits
40 entries one at a time, so that their append messages (83 or 84 in the runs below)
wait in the follower's inbox, then lets the sync go on and counts the follower's syncs
until it has applied what the leader applied. It must catch up in at most 5. On this
change: 2 syncs, with batching on and off. With the change taken out: 82, and the test
fails, in both modes. The raftnode and assignd packages' tests pass in both modes.

Known-bad inputs, planted faults to be run three times each on the commit that merges,
from a clean copy (the pull request gives the result), each making the test fail with its
count of syncs: the waiting messages not stepped (with batching on, and off); only one
more stepped; stepping stopped after the first; and the messages stepped after the Ready,
one per Ready.

### What it doesn't show

- The numbers here come from probes and trials on one machine, not from the measurement.
- Whether the Phase 1 target is met now: that needs the measurement again from `main`.
