## 2026-12-21: does the server's timer see lock waits?

The lock rule is decided on the server's own call times, so they must include time spent
waiting for the index lock. To show it, a build with the `faultinject` tag can hold the
index's read lock at intervals, as a slow query would (`-fault-read-hold-every`,
`-fault-read-hold-for`). A normal build doesn't contain it; a test checks the symbol table.

Two tests under the tag (run in CI) check that an update waits for a held lock, and that the
server's call time includes that wait. With the hold made to take no lock, both fail.

### Prediction, written before the run

The lock is held for 50 ms every second. An update arriving at a random moment finds it
held with probability 5%, and then waits between 0 and 50 ms, evenly spread. So the share
of updates waiting longer than w is (50 ms − w) / 1,000 ms, which gives a p99 wait of 40 ms
and a p99.9 wait of 49 ms, on top of the normal call time.

### Result

35 s runs, the first 5 left out, from commit `ec19aa2` with no uncommitted changes: 10,000
vehicles, 2,000 updates/s in batches of 10 (6,000 update calls measured), 500 queries/s at
k = 10, `indexd` on CPUs 0–3 and the generator on 4–7, mutex profile on in both runs. Both
runs were valid, and the update stream never hit its in-flight limit.

| UpdateLocations | Server p99 | Server p99.9 | Generator p99 | Generator p99.9 |
|---|---|---|---|---|
| Without the holds | 0.12 ms | 0.21 ms | 1.6 ms | 2.0 ms |
| Holding the read lock 50 ms every 1 s | 40.2 ms | 50.0 ms | 40.5 ms | 49.1 ms |
| Predicted with the holds | 40 ms + 0.1 | 49 ms + 0.2 | | |

The server's p99 rose by 40.1 ms, as predicted. Its bucket at p99 spans 36.2 to 43.1 ms.
So the server's timer sees lock waits, and the baseline can use it for the rule.

Queries waited too: FindNearest's server p99 rose from 0.13 ms to 37.3 ms, although
queries only read. Go's read-write lock makes new readers wait once a writer is waiting,
so one slow reader holds up the next writer, and every reader after it.

### What the mutex profile shows

I expected the profile to blame the planted reader. It didn't. Of 25.2 s of waiting in the
measured 29.5 s, it charges 1.4 s to the reader (`HoldReadLock`) and 23.8 s to updates
releasing the lock (`Index.Apply`).

Go charges a wait to whoever's unlock ends it. The reader ends only the first waiting
update's wait at each hold: 30 holds of about 47 ms, which is the 1.4 s. The updates queued
behind that one, and the queries queued behind them, are let go by the updates' own unlocks,
so those waits are charged to `Apply`. Without the holds, the profile showed 19 ms of waiting
in all.

So the profile shows *where* time is lost to waiting, here the index lock, but not *who
started* the queue. That is enough for the check the rule needs: whether time goes into
waiting for the index lock at all.

