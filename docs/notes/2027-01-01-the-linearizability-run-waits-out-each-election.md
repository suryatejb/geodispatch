## 2027-01-01: the linearizability run waits out each election

An AI tool wrote this, and I have not reviewed it.

`TestContendedHistoryIsLinearizable` ([the Porcupine check](2026-12-23-the-porcupine-check.md))
kills each of its three replicas in turn and must then see a failover: some client's try
has to meet a change of leader or term (`changed`). After the stall fix (#49), it
sometimes failed with "no try saw the leader or the term change: the run did not fail
over". The AI tool found it while merging `main` into the failure test's branch (#21), and
ran it on my laptop (WSL, 16 logical CPUs, under the race detector, four CPUs per run,
with another fault run on the other CPUs). Every run below passed the sleep check.

### Reproduced

| Tree | Runs | Failed, "did not fail over" |
|---|---|---|
| `main` at a6d9ca8 | 8 | 1 |
| #21 with `main` merged in | 8 | 2 |
| the same, with Raft's log on and each kill's time logged | 10 | 2 |
| this fix's wait on `main` at a6d9ca8, before its commit and before the run-length check below | 24 | 0 |

So it is `main`'s, not the merge's.

### The cause

#49 moved the test replicas from a 20 ms to a 40 ms tick, at 50 election ticks, so that
their shortest wait is at least twice the worst stall seen on CI. A follower's election
timeout is then 2 to 4 s (50 to 99 ticks), where it was 1 to 2 s. The run's schedule was
not changed with it: each kill is followed by 1 s down, a restart, and 1.5 s more, about
2.5 s in all before the next kill, or before the end of the run after the last kill.

With Raft's own log on, the two failing runs showed:

- the leader was the last replica killed; the first pre-vote came 2.4 s after the kill,
  and the run ended 0.06 s later, with no try left to meet the change;
- the leader was the first replica killed, and the election came 3.5 s after the kill,
  after the next replica had been killed and while it was restarting.

In the passing runs, the election after a kill of the leader came 2.0 to 3.1 s after it.
In one passing run, the last replica killed was also the leader and its election came
after the run ended; that run saw another change. So at the 40 ms tick, whether a kill of
the leader shows up as a failover depends on where in the 2 to 4 s the election falls.

### The fix

The load now stays on after each kill for `afterEachKill`: the test replicas' longest
election timeout (twice their election ticks, 4 s) and half a second more, counted from
the kill, and at least 1.5 s after the restart as before. The run grows from about 9 s to
about 15 s, still well under the 30 s lease the model leaves out.

Two checks keep it so:

- `TestTheKillsLeaveTimeForAnElection` fails if `afterEachKill` is not past the longest
  election timeout, or if the kills' waits alone reach a lease (30 s);
- the test itself fails if the run was shorter than its waits (the 1.5 s before the kills
  and three times `afterEachKill`), so a loop that stops waiting for `afterEachKill` is
  caught in every run, not only when its election happens to fall late.

No assertion changed: the run still has to see a replica down, a failover, retries and
stale completes, and a linearizable history.
