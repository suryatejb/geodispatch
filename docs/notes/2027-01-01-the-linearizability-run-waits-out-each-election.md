## 2027-01-01: the linearizability run waits out each election, and its clients spread out

An AI tool wrote this, and I have not reviewed it.

`TestContendedHistoryIsLinearizable` ([the Porcupine check](2026-12-23-the-porcupine-check.md))
kills each of its three replicas in turn and must then see a failover: some client's try
has to meet a change of leader or term, which the replica answers as "the leader changed;
the proposal's outcome is unknown" (`changed`). After the stall fix (#49), it sometimes
failed with "no try saw the leader or the term change: the run did not fail over". The AI
tool found it while merging `main` into the failure test's branch (#21), and ran it on my
laptop (WSL, 16 logical CPUs, under the race detector, four CPUs per run, with other runs
on the other CPUs). Every run below passed the sleep check: each run's elapsed time on
WSL's clock, on Linux's monotonic clock and on Windows' clock agreed within 2 s, and a
heartbeat written every 10 s beside it had no gap over 30 s, so the laptop did not sleep
during it.

### Reproduced

| Tree | Runs | Failed, "did not fail over" |
|---|---|---|
| `main` at a6d9ca8 | 8 | 1 |
| #21 with `main` merged in | 8 | 2 |
| the same, with Raft's log on and each kill's time logged | 10 | 2 |
| the same, with every client try logged as well | 16 | 4 |
| a first fix (the longer wait only, 4.5 s), before its commit | 24 | 0 |

So it is `main`'s, not the merge's; the test's loop is the same in the first four. The
first fix passed 24 runs, but the first review of this pull request pointed out that its
account of the failures did not explain why no try met the change, so the AI tool logged
every try, which showed the second cause below.

### The causes

Two, seen in the runs with every try logged (the times are from the replicas' and the
test's own logs, on one clock):

**The run can end before the election.** #49 moved the test replicas from a 20 ms to a
40 ms tick, at 50 election ticks, so that their shortest wait is at least twice the worst
stall seen on CI. A follower's election timeout is then 2 to 4 s (50 to 99 ticks), where it
was 1 to 2 s. The run's schedule was not changed with it: each kill is followed by 1 s
down, a restart, and 1.5 s more, about 2.5 s in all before the next kill, or before the end
of the run after the last kill. In one failing run, no election came before the end, 2.5 s
after the last kill.

**The clients herd.** After a failed try, a client tried the next replica in turn. The
tries that fail together, all at once at a kill or all at their 1 s deadline, then all move
on together, so the six clients end up waiting on one replica. A change is seen only by
the tries waiting on the replica it happens on, so one on another replica, or in the
10 ms between tries, meets none:

- replica 2 started a pre-vote 2.2 s after the last kill, while all six tries in flight
  were waiting on replica 1; they ended at their deadline;
- replica 1 started a pre-vote 17 ms after the last kill, while no try was in flight: all
  six had just failed together on the killed replica and were in their 10 ms pause;
- replica 1 won a new term with replica 3's vote while all six tries were waiting on
  replica 2, which learned of the new term 1 ms after the six tries' deadline.

### The fixes

**The load stays on after each kill for `afterEachKill`,** counted from the kill: the test
replicas' longest election timeout (twice their election ticks, 4 s) and twice the worst
stall seen on CI (2 × 900 ms) more, 5.8 s, and at least 1.5 s after the restart, as before.
The timeout is counted in ticks, and a replica that stalls counts its ticks late, so in
wall time the election can come later than 4 s; the margin covers a stall as long as the
worst seen on CI on the way, twice over. This is computed, not measured on CI: the runs
here are on my laptop.

**After a failed try, a client tries one of the other replicas at random,** so clients that
fail together spread out. A client still stays on a replica that answered it.

Checks:

- `TestTheKillsLeaveTimeForAnElection` fails if `afterEachKill` is under the longest election
  timeout and twice the worst stall, or if the run it implies (1.5 s, three waits and the
  last tries' 1 s deadline) reaches a lease (30 s), which the model leaves out; the test
  itself still fails any run that took 30 s;
- the test fails if the load stayed on for less than `afterEachKill` after any one kill,
  until the next kill or the end of the load;
- the test now logs how long the run and Porcupine's check took, and how many tries found a
  replica down and how many saw a change.

No assertion changed: the run still has to see a replica down, a failover, retries and
stale completes, and a linearizable history. The spreading of the clients has no planted
fault of its own: undone, it makes the test fail only in some runs, and the gate's faults
must fail every run.

### Runs with the fixes

Before the commit, 24 runs under race, on my laptop as above: all 24 passed. From their own
log lines: the load ran 18.9 s in each, the 1.5 s before the kills and three waits of
5.8 s, with each restart inside its wait (about 9 s before, in the runs with Raft's log on); in
every run, 12 to 24 tries found a replica down and 6 to 18 saw a change of leader or term;
Porcupine took 0.03 to 0.05 s for the longer history, against its 20 s limit; each test took
24 to 25 s. The runs on the final commit are the planted-fault runs' baselines and CI.
