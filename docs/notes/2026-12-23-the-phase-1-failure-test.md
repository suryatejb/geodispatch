## 2026-12-23: the Phase 1 failure test

An AI tool wrote this, and I have not reviewed it.

The outline's Phase 1 failure test: "kill the leader under load; measure write
unavailability; check no acknowledged assignment is lost; a lagging replica catches up
from a snapshot." It is `TestFailureLeaderKilledUnderLoad` in
`cmd/assignd/failure_test.go`, with the checks in `check/history`.

### What one run does

1. Three `assignd` processes on 127.0.0.1, with `-snapshot-every 20 -keep-entries 100`,
   so the log is compacted often, and a replica that misses a few hundred entries must
   install a snapshot.
2. The leader is found from the replicas' own log lines ("replica N is the leader at
   term T", with the time each was logged; the highest term wins). Replicas also log
   every term they reach and every time a leader stops leading. One follower is
   stopped: it will lag behind.
3. Four clients run assign and complete cycles, each on its own vehicle and with its
   own rotation over the three replicas, and every call is recorded with its start, end
   and outcome. A call whose outcome is not known (UNAVAILABLE, DEADLINE_EXCEEDED,
   CANCELED) is sent again with the same idempotency key, to the client's next replica,
   until it has a result; each try has 300 ms and is a recorded operation. A call
   refused with any other error, UNKNOWN included (the replica never sends it), stops
   its client, and the checks report it.
4. Once 2,000 writes have been answered under load, the stopped follower restarts. The
   leader, which keeps 100 entries and snapshots every 20, has compacted its log past
   anything the follower can still get from the appends queued for it (below), so the
   follower must install a snapshot; the test waits for its "installed a
   snapshot" line, with the leader still running, and then for it to answer a write
   itself, which it does only once it has applied that write and everything before it.
5. With all three replicas running, the leader is killed with SIGKILL, and the load
   goes on for `afterKill`: 12.9 s at the tick of the tests about elections (before this
   branch took in the stall fix, 2 s; see "After merging the stall fix" below). The kill
   counts only if no replica had logged a term above the leader's, and the leader had
   not logged stepping down, before it. The two replicas left are a majority, so the
   time until writes are answered again is the failover itself.
6. The load stops. The third replica is killed, and the killed leader comes back from
   its disk. Every write committed after the kill was on both replicas left, so only
   the lagging replica holds them all, and it must win the election. The read-back is
   sent to the lagging replica alone: a replica answers with the result of applying the
   command on its own state machine, so the answers come from the state it built from
   its snapshot. Installing a snapshot is not enough: the state it built must be right.
7. Every acknowledged assign is sent again, exactly as it was. It must come back as a
   retry of the same assignment, with the same fencing token; the assignment it names
   must still exist; and where the client's complete was acknowledged, it must be
   completed. There is no read API yet; the idempotency key is how the test reads an
   assignment back.

`check/history.Check` then reports a problem for each of these: no replica killed; no
leader known at the kill; the replica killed was not the leader; the term lines missing;
an election begun, or the leader stepped down, before the kill; no write in flight at the
kill and none answered in the 200 ms before it (the kill was not under load); no leader
logged after the kill at a higher term, other than the killed one and the one before (checked apart
from which replica the test meant to kill); no replica left behind; the lagging replica
caught up without a snapshot; the read-back served by a replica other than the lagging
one; an assign that succeeded with no assignment; an acknowledged assign not read back,
read back refused or different, or its assignment gone;
an acknowledged complete lost; a complete refused; any call refused with an error; no
write answered after the kill; a client with no write answered after the kill; a write
started after the kill answered before the new leader's line (no write can be committed
before there is a leader); nothing acknowledged at all (a run that checked nothing).

Write unavailability is the longest, over the clients, of the time from the kill (taken
just after the signal is sent) to the end of the client's first write started after the
kill that got a result: every client must resume, so one fast client can't hide the
others. Each client's time is reported, and so are the time to the new leader's
"is the leader" line and to the first answered write from any client. The longest gap
between two answered writes over the whole run is reported beside them.

The replicas' log lines are read by `check/history` (`ParseLog`, then `Run.FromLogs`),
which unit tests cover on canned lines, one case for each filter (a step-down after the
kill, at an older term or by another replica does not count; a term reached at the kill
does not; an install by another replica, or before the lagging replica's restart, does
not; the first election after the kill is the earliest line). A line in a known shape
whose time or number does not parse is an error, so that a change in the format can't
make the checks see nothing.

### Known-bad runs, run for real

The test also runs three real runs that must fail the checks, and passes only if each
is flagged with exactly its own problems, and no other:

- the kill hits the other follower, so the leader is never killed ("the leader was not
  killed" and "no new leader after the kill");
- `-snapshot-every 1000000`, so the lagging replica catches up from the log ("caught up
  without installing a snapshot");
- the clients pause, nothing is in flight, and the kill comes 400 ms after the last
  answered write ("the kill was not under load").

Each run saves, where `GEODISPATCH_FAILURE_OUT` names, a summary (JSON) and every
operation with its start and end in milliseconds from the kill (CSV): what a failover
chart is drawn from.

`check/history` has its own unit tests: a good run, and one known-bad run for each
check.

### For this, the replica gained

- four log lines in `internal/raftnode`: when a replica reaches a new term, becomes the
  leader, stops being the leader, and installs a snapshot;
- two `assignd` flags, `-snapshot-every` and `-keep-entries`, passed to the replica's
  config (0 keeps the defaults).

### What it does not cover

- One kill per run, of one process. No partitions, delays or message loss here: those
  are in the fault-injecting transport's tests.
- Unknown outcomes include calls refused because the replica was down, which certainly
  did nothing. The test does not tell those apart; it only needs every acknowledged
  assign to survive.
- The numbers come from a laptop under WSL, with a 20 ms tick: they show the test works,
  not what the service would do in production.
- A restarted replica reuses its old 127.0.0.1 ports. If another process takes one in
  the meantime, the restart fails and so does the test (a false failure, never a false
  pass). `TestThreeReplicas` has the same exposure.
- Log times are local wall-clock times, compared with the test's own clock. A clock
  step during the run (the host waking from sleep, a daylight-saving change) could put
  a line on the wrong side of the kill: a false failure or, in principle, a wrong
  leader; it has not happened in the runs so far.

### After the first review

The first review found that the run killed the leader while one of the other two
replicas was still stopped. That left no majority until the test restarted it, so the
"unavailability" measured mostly a sleep in the test. The run now lets the lagging
replica catch up before the kill, and kills the leader with all three running. The
review also found that "the leader was killed" compared two values the test set itself;
the leaders are now taken from the replicas' timestamped log lines, and the new-leader
check stands apart from it. Several checks gained known-bad cases of their own.

### After the second review

The second review found that the read-back went to all three replicas in turn, so some
of it was answered by the killed leader's own state, rebuilt from its disk, and not by
the lagging replica's: it now goes to the lagging replica alone. It found that the
replica taken for the leader could already have stepped down, with an election under
way and nothing logged; replicas now log every term change and every step-down, and the
kill is checked against both. So that these checks cannot pass by silence, missing term
lines are a problem of their own, and `TestStepDownIsLogged` kills both followers of a
leader and requires its step-down line. Known-bad runs must now be flagged with exactly their own
problems. A read-back must also answer OK, and an assign that succeeds without an
assignment is a problem.

### After the third review

The third review found that the term and step-down lines were read right after the
kill, while a line logged just before it could still be in the pipe from the replica:
they are now read after the victim has exited and the load has stopped, and the leader
before the kill is read again then. It found that nothing required the kill to happen
under load: a write must now be in flight at the kill, or answered in the 200 ms before
it. And it found that "the lagging replica caught up before the kill" was claimed, not
checked: the lagging replica must now answer a write itself before the kill.

### After the fourth review

The fourth review found that the outage ended at the first answered write from any
client, so it passed if one client resumed, and included each client's own waits (a 1 s
deadline per try, one rotation shared by all). Every client must now resume, each one's
time is reported with the election's, tries have 300 ms, and each client keeps its own
rotation. It found that the log-line filters and the under-load rule had no known-bad
input: the filters moved into `check/history` with unit tests, and the under-load rule
has its own real known-bad run. And it found that the planted lost completion was caught
for its own reason in only one run of three: the others failed earlier, waiting for the
lagging replica's snapshot. The plant now acknowledges a complete without applying it,
which keeps the state valid, and every planted fault must now fail with its own message
in each of three separate runs.

### After the first CI run

The first run of this test on GitHub's runners (the night's runs had started no job)
failed in the race job, and the same way on my laptop under `-race` with the test held
to 2 CPUs: the lagging replica's write before the kill timed out, try after try, or
found its first try applied and was refused. Three causes, each fixed:

- A replica that installed a snapshot never answered the writes it was waiting on, as
  their entries were inside it. That is a bug in `internal/raftnode`, fixed in its own
  pull request (#28): they now get an unknown outcome at once.
- With 5 entries kept before each snapshot, the restarted replica under `-race` kept
  falling behind again while it installed one: 52 snapshots in 15 s in one run. The
  leader now keeps 100, and the replica still has to install a snapshot (next).

The second CI run failed too, in the run where the leader is never killed: the replica
did not install a snapshot within 20 s, and it failed the same way on my laptop under
`-race` on 2 CPUs, in about one run in three, also with a wait for 300 answered writes
in place of the fixed 1.5 s. Logging each message on both ends of the transport, in a
throwaway copy, showed why: the restarted replica got only appends and heartbeats, and
no append was rejected. The leader's transport queues the messages for a peer that is
down (up to 1,024), and Raft keeps up to 256 appends in flight; after the restart the
queued appends arrive in order, and when they reach past the start of the leader's
log, the replica catches up from them, and needs no snapshot. With four clients, each
with one call open, and the leader's lease expiry, an append holds at most 5 entries,
so the queued ones reach at most 1,280 entries past the replica's last. The test now
waits for 2,000 answered writes, each an entry, which puts the start of the leader's log
(100 kept, a snapshot every 20) well past that. The planted fault that restarts the
replica at once (`lag-writes-none`) shows the wait is what makes the snapshot needed.
That queue is safe for Raft (the appends are in order and from the leader's term) and
is not changed here.
- The test sent that write again after a try timed out, and refused STALE_SEQ, which the
  second try gets when the first was applied. Now a try with an unknown outcome is sent
  again, the same write, and STALE_SEQ counts only after such a try.

### Numbers from one run

From a run of the test at the commit that merged main, with #28, into this branch after
the first CI run's fixes, on 2026-12-23, saved outside the repository: three replica processes on one laptop (WSL, 16 logical
CPUs, a 20 ms tick), four clients, not a distribution, and nothing of it on AWS.

| | |
|---|---|
| Operations recorded / assignments acknowledged / outcomes unknown / refused | 1,289 / 633 / 25 / 0 |
| The new leader's line, after the kill | 324 ms |
| The first write answered, after the kill | 342 ms |
| Every client answered again (write unavailability) | 347 ms (clients: 342, 345, 343, 347 ms) |
| Longest gap between two answered writes | 341 ms |
| Snapshots the lagging replica installed | 1 |
| Problems | none |

Each of the three known-bad runs in the same test was flagged with exactly its own
problems. The election takes most of the outage: 18 ms pass between the new leader's
line and the first answered write. A follower starts an election only after hearing
nothing from a leader for its randomized election timeout, 10 to 19 ticks, which is a
wait of about 8 to 19 ticks (about 160 to 380 ms here; the
[election timeout's notes](2026-12-24-the-election-timeout.md) say why the shortest is
two ticks less), so this number moves with the tick and that timeout more than with
anything the test measures.

### After merging the election timeout (#40)

The election timeout became a setting (`-election-ticks`), and the `cmd/assignd` test
replicas now run at 50 ticks, not the production 10. This test measures a failover,
and `TestStepDownIsLogged` a CheckQuorum step-down, both counted in election timeouts,
so both give their replicas the production 10 (`productionTicks`) and check, from the
start line of each replica's every start, that it runs at it (`requireProductionTicks`).
The numbers above were taken at 10 ticks, so they stand. The other tests in
`cmd/assignd/failure_test.go` run at 50 ticks.

At their 20 ms tick, 10 ticks is a shortest wait of about 160 ms. That meets the
election timeout's rule against my laptop's slowest sync (90 ms) but not against the
slowest seen on CI (203 ms needs 406 ms), and two of CI's samples, 167 and 203 ms, came
from this test's own replicas. So this test, and `TestStepDownIsLogged`, can see an
unplanned election on CI, which fails the run; the
[election timeout's notes](2026-12-24-the-election-timeout.md) list them, and issue #42
tracks it. That was so until this branch took in the stall fix, in the next section.

### After merging the stall fix (#49)

Main's stall fix (#49) gave the tests about elections their own tick: they run at the
production 10 ticks, but at a 250 ms tick (`electionTestTick`), so that a follower's
shortest wait, about 8 ticks or 2 s, is at least twice the worst stall seen on CI
(900 ms), and a test checks that rule (`TestTheElectionTestsWithstandTheWorstStall`).
Merging main into this branch, the AI tool gave this test and `TestStepDownIsLogged` the
same timing: `productionTicks` now also sets `-tick` to `electionTestTick`, and
`requireProductionTicks` checks both from each start line. The load after the kill ran
for 2 s, which at a 20 ms tick was several elections long but at a 250 ms tick is under
one. It now runs for `afterKill`: two of the longest election timeouts (twice 10 ticks,
5 s at 250 ms, each), so that a split vote, which takes another election, still ends in
time; one stall as long as the worst seen on CI (900 ms) on the way; and the 2 s the test
gave the clients before: 12.9 s in all. A first version had one election timeout and the
2 s, 7 s in all; a review found that it left a split vote or one such stall no room, so
that a correct run could fail with a client that had no write answered after the kill.
A shortest wait of 2 s is ten times the 203 ms sync the last section found too slow for
the 20 ms tick. No red CI run of this branch is shown to have come from a slow sync
(the pull request's description lists them all). Two came from the replicas' one-minute
limit ([the notes on a replica that loses its leader](2026-12-23-what-a-replica-that-loses-its-leader-shows.md)).
The one on a6f90bf had an unplanned step-down at the 20 ms tick: its log shows the
leader's only follower ticking 100 to 260 ms apart, against an election timeout of
about 200 ms. That those late ticks made the leader step down is inferred from the log,
not shown (issue #42).

The numbers in "Numbers from one run" were taken at the 20 ms tick, so they describe
that timing only. At the 250 ms tick the AI tool expects the election, and with it the
write unavailability, to take about twelve times as long (anticipated, not yet measured).
They are not Phase 1 measurements either way: at 10 ticks of 250 ms a follower waits at
least about 2 s before it campaigns, so the unavailability this test measures can't be
compared with the outline's 2 s failover target, which is for production's 10 ticks of
100 ms. The Phase 1 measurements come from `main`, with their own runs, and need this
test, or a run like it, at production's tick (issue #66).

Two of main's test fields clashed with this branch's names: `internal/raftnode`'s
`logf` (this branch's cluster already has a `logf` for the replicas' log) and
`cmd/assignd`'s `report` (this branch has a `report` method, and `go vet` refused the
pair). Both became `reportf`.

`main` had also moved `internal/raftnode`'s test tick from 10 to 40 ms. This branch's
`TestSlowSyncsAndLateTicksAreLogged` matched its log lines on "(the tick is 10ms)", so after
the merge it found no line and failed; its patterns are now built from `testTick`. Its
slowed syncs are five ticks, 200 ms now, still over the tick that makes a sync slow. The
same run of the tests under the race detector, which the AI tool made on my laptop (WSL
2) from a clean copy of the merged tree (`race21-premerge-20270101T0034Z`), also failed
`main`'s own `TestContendedHistoryIsLinearizable`, which was `main`'s flaky test, fixed
in #59 and merged here with it.
