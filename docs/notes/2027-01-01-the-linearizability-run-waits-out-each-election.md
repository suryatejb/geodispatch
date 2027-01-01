## 2027-01-01: the linearizability run waits out each election, and its clients spread out

An AI tool wrote this, and I have not reviewed it.

`TestContendedHistoryIsLinearizable` ([the Porcupine check](2026-12-23-the-porcupine-check.md))
kills each of its three replicas in turn and must then see a failover: some client's try
has to meet a change of leader or term, which the replica answers as "the leader changed;
the proposal's outcome is unknown" (`changed`). After the stall fix (#49), it sometimes
failed with "no try saw the leader or the term change: the run did not fail over". The AI
tool found it while merging `main` into the failure test's branch (#21), and ran it on my
laptop (WSL, 16 logical CPUs, under the race detector). Each set of runs ran one after
another on four CPUs of its own: two sets at once (CPUs 8-11 and 12-15) in the runs before
the second review, three at once (CPUs 4-7, 8-11 and 12-15, 16 runs each) in each batch of
48 after it, with other work on the other CPUs. Every run below passed the sleep check:
each run's elapsed time on WSL's clock, on Linux's monotonic clock and on Windows' clock
agreed within 2 s, and a heartbeat written every 10 s beside it had no gap over 30 s, so
the laptop did not sleep during it.

### Reproduced

| Tree | Runs | Failed, "did not fail over" |
|---|---|---|
| `main` at a6d9ca8 | 8 | 1 |
| #21 with `main` merged in | 8 | 2 |
| the same, with Raft's log on and each kill's time logged | 10 | 2 |
| the same, with every client try logged as well | 16 | 4 |
| a first fix (the longer wait only, 4.5 s), on `main` at a6d9ca8, before its commit | 24 | 0 |

So it is `main`'s, not the merge's; the test's loop is the same in the first four. The
first fix passed 24 runs, but the first review of this pull request pointed out that its
account of the failures did not explain why no try met the change, so the AI tool logged
every try, which showed the second cause below.

### The causes

Two. A try meets a change only if it is waiting on the replica the change happens on, at
the moment it happens: a replica that loses its leader (a pre-vote sets it to none) or
learns a new term answers the proposals waiting on it with "outcome unknown".

**The run can end before the election.** #49 moved the test replicas from a 20 ms to a
40 ms tick, at 50 election ticks, so that their shortest wait is at least twice the worst
stall seen on CI. A follower's election timeout is then 2 to 4 s (50 to 99 ticks), where it
was 1 to 2 s. The run's schedule was not changed with it: each kill is followed by 1 s
down, a restart, and 1.5 s more, about 2.5 s in all before the next kill, or before the end
of the run after the last kill.

**The clients herd.** After a failed try, a client tried the next replica in turn. The
tries that fail together, all at once at a kill or all at their 1 s deadline, then all move
on together, so the six clients end up waiting on one replica, and a change on another
replica, or in the 10 ms pause between tries, meets none.

Each of the six failing runs with Raft's log on, from the replicas' and the test's own logs
(one clock). In every one, the leader's kill was followed by no change that a try met.
The last column is the AI tool's inference from each row, not something the runs show:

| Run | What happened after the leader's kill | Which fix alone would likely have been enough |
|---|---|---|
| Raft's log, b1 | the leader was killed last; the first pre-vote came 2.44 s after, 0.06 s before the end: a change inside the run, which tries still in flight could have met. The tries were not logged | not known; likely either |
| Raft's log, a4 | the leader was killed first; there was no leader until 3.55 s after, 1.04 s after the next kill, inside the run. The tries were not logged, so why none met it is not known; it fits herding | not known |
| every try, a6 | the leader was killed last; replica 2's pre-vote came 2.17 s after, 0.33 s before the end, and no new term came before the end (why the pre-vote led to no new term is not known: no vote messages were kept). All six tries in flight were waiting on replica 1 | likely either: a longer wait lets the election finish; spread clients would have had tries on replica 2 at its pre-vote |
| every try, b4 | the leader was killed second; replica 1's pre-vote came 2.525 s after, 17 ms after the next kill (of replica 3), when all six tries had just failed together on replica 3 and were in their pause; replica 1 won a new term 9 ms later, 2.49 s before the end, with replica 2 already at that term; no later change on replicas 1 and 2; replica 3, restarted, joined the new term 1.18 s before the end; the run counted no try that met any of these | likely the longer wait (the election well before the next kill); whether the random pause alone would have helped is not known |
| every try, b5 | the leader was killed last; replica 1 won a new term with replica 3's vote 1.98 s after, 0.53 s before the end, while all six tries were waiting on replica 2, which learned of the term 1 ms after their deadline | spreading the clients |
| every try, b7 | the leader was killed last; no pre-vote came in the 2.5 s before the end | the longer wait |

So neither fix alone likely covers every run: b5 likely needs the spreading, b7 the longer wait.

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

**After a failed try, a client pauses 10 ms and up to 100 ms more, at random,** where it
paused 10 ms. Picking a replica at random spreads the clients over the replicas but not
over time: tries that fail together, at a kill or at their 1 s deadline, would otherwise
start and end together from then on. b4 (all six in their pause) and b5 (all six just past
their deadline) were misses in time as well as on one replica, under the old step to the
next replica, so they do not show what is left once clients pick replicas at random. The
pause was added because of the 48 runs on de30c03 below, in which one run had only 1 try
that saw a change, and another 2.

What is left to chance: the fixes make a miss less likely, not impossible. The longer wait
makes the election after a kill of the leader come inside the run, if no replica stalls
longer than the margin; but a try still has to be waiting on a replica at the moment its
leader or term changes, and six clients spread at random can still all be on another
replica, or all between tries, at that moment. `changed > 0` still depends on chance. How
likely a miss is, is only bounded by the runs below: with none failing in n runs, the
failure rate is under about 3/n, with 95% confidence. These bounds are for this laptop and
the way the runs were made, not for CI, and they treat the runs as independent, which runs
sharing a machine at the same time are not quite.

Checks:

- `TestTheKillsLeaveTimeForAnElection` fails if `afterEachKill` is under the longest election
  timeout and twice the worst stall, or if the run it implies (1.5 s, three waits, and the
  last tries' 1 s deadline with the pause of up to 110 ms after a failed one) reaches a
  lease (30 s), which the model leaves out; the test itself still fails any run that took
  30 s;
- the test fails if the load stayed on for less than `afterEachKill` after any one kill,
  until the next kill or the end of the load;
- the test now logs how long the run and Porcupine's check took, and how many tries found a
  replica down and how many saw a change.

The outcome assertions are unchanged: the run still has to see a replica down, a failover,
retries and stale completes, and a linearizable history; the check on the run's length
now checks each kill's wait as well, after the check for an illegal history, so that an
illegal history is still reported first. The spreading of the clients has no planted
fault of its own, nor has the random pause: undone, either makes the test fail only in
some runs, and the gate's faults must fail every run.

### Runs with the fixes

Before the commit, 24 runs under race, on my laptop as above, on exactly the tree of
12a4bf0 (the diff they ran was compared with the commit's): all 24 passed, which bounds the
failure rate under about 12%. From their own log lines: the run took 18.9 s in each, from
the start of the load to the end of the halt, the 1.5 s before the kills and three waits of
5.8 s, with each restart inside its wait (about 9 s before, in the runs with Raft's log on); in
every run, 12 to 24 tries found a replica down and 6 to 18 saw a change of leader or term;
Porcupine took 0.03 to 0.05 s for the longer history, against its 20 s limit; each test took
24 to 25 s.

Then 48 runs on de30c03 (the first two fixes, after the second review), from a clean copy,
16 one after another on each of three sets of four CPUs, the three sets at once: all 48
passed, but the fewest tries that saw a change in a run was 1, and the next fewest 2; the
other 46 had 6 to 18. A run with 1 was one try away from failing, so a miss was still
likely enough to matter, and the random pause above was added.

With the pause, before its commit, 48 runs the same way, on a clean copy of de30c03 with
the pause's diff applied (it changes only the test file, and the copied test file was
compared with the one committed): all 48 passed, with 4 to 18 tries that saw a
change in each run, 7 to 23 that found a replica down, and as many calls, assignments and
conflicts as without it (means of 630 assignments and 2051 conflicts a run, against 613 and
2020). 48 runs cannot show that the pause lowers the failure rate; they show the fewest
changes seen rose from 1 to 4 and the load did not drop. Together with the 48 before it,
96 runs with the spreading and the longer wait passed, which bounds the failure rate at
about 3%, if the pause does not raise it.
