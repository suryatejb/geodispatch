# Results

One section per phase: what was built, how it was measured, and the numbers. Every number
comes from saved output; the [engineering notes](engineering-notes.md) say how each was
produced. Nothing here ran on AWS.

## Results at a glance

| Phase | Result | Where it ran | Target |
|---|---|---|---|
| 0 | Nearest-k p99 1.47 ms, p99.9 1.82 ms at 2,000 queries/s, k = 10, with 10,000 updates/s (open loop, from each request's scheduled time) | One process, local (WSL), 4 server CPUs | Phase 0's: p99 under 20 ms, p99.9 under 50 ms (revised after Phase 0: under 10 ms and 25 ms, end to end through the gateway) |
| 0 | One index process kept up with 1,280,000 updates/s; at 2,560,000 it no longer did | Same | Phase 0's: 10,000 updates/s (revised after Phase 0: the index tier keeps up with 100,000) |
| 0 | The single index lock stays: updates were not slower with queries (ratio 0.31; the rule needed above 3 and above 5 ms) | Same, on 2 and 4 server CPUs | A rule written before the runs |
| 1 | Leader killed under load: writable again in 1.66 s at the median, 1.88 s at the longest, of 10 runs at production's timing; every client within 2 s in every run | Three replicas and four clients, local (WSL), CPUs 0–7 | Affected shard writable again within 2 s: met |
| 1 | With batching, 250 assignments/s with every run's assign p99 under 500 ms (34 to 119 ms), commit p50 6.7 ms; at 500/s one run's p99 was 871 ms. Without batching, no rate counted | Three replicas and one generator, local (WSL), CPUs 0–9 | 500 assignments/s with every run's assign p99 under 500 ms (a provisional limit): not met |

## Phase 0: skeleton and baseline

**What was built:** the gRPC API (`buf` lint and breaking-change checks), `indexd` (one
process with an in-memory H3 index of available vehicles, last-writer-wins by each
vehicle's `seq`), and `cmd/loadgen`, an open-loop load generator with rush-hour and Zipf
demand. Malformed and out-of-order updates are rejected or dropped, and counted. CI runs
the tests with the race detector, the fuzz targets, lint, a secret scan and govulncheck.

**Status:** done. The revised targets it proposed in the
[engineering notes](notes/2026-12-22-the-baseline-results.md#proposed-revised-targets): I
approved them on 2027-01-01, and they are now in the [outline](outline.md#2-goals-targets-and-non-goals).

**How it was measured:** `bench/baseline.sh` ran 22 settings, 64 runs (three per setting,
one for a check that needed only one): 70 s, of which the first 10 s are a warm-up; 10,000 vehicles; updates in batches of 100; at most
256 calls in flight per stream. `indexd` ran on virtual CPUs 0–3 (two cores, or 0–1, one
core) and the generator on CPUs 4–7, of 16, on one machine under WSL, over 127.0.0.1. Latency is measured from each
request's scheduled time, so a slow server cannot slow the schedule down. A run counts only
if it sent at least 99% of its schedule, every measured request was answered, and the
server rejected no update. The rules for judging the results were written down before the
runs; one was amended after the first runs, as the notes record. The run files are in `bench/results/phase0`; `bench/summarize.py` and
`bench/plot.py` produce the tables and charts from them.

**The numbers** (medians of three valid runs, ms):

| k | p50 | p99 | p99.9 | Server p99 |
|---|---|---|---|---|
| 1 | 0.68 | 1.46 | 1.77 | 0.08 |
| 5 | 0.70 | 1.47 | 1.74 | 0.10 |
| 10 | 0.71 | 1.47 | 1.82 | 0.13 |
| 50 | 0.78 | 1.55 | 1.93 | 0.32 |

![Grouped bars of FindNearest p50, p99 and p99.9 for k = 1, 5, 10 and 50; all p99 values lie between 1.46 and 1.55 ms](../bench/charts/phase0-latency-by-k.png)

*Nearest-k latency by k, from each request's scheduled time, at 2,000 queries/s with
10,000 updates/s. Drawn on 2026-12-22 by `bench/plot.py` from `summary.json`, which
`bench/summarize.py` makes from the run files.*

- **Update throughput:** one process kept up with 1,280,000 updates/s (12,800 calls/s),
  with 2,000 queries/s alongside. At 2,560,000 updates/s, two of three runs sent less than
  99% of their schedule; the server's update p99 rose to 26 ms and calls queued at the
  generator's in-flight limit, which points to the server as the limit.
- **Queries without updates:** p99 1.39 ms. **Poisson arrivals:** p99 1.48 ms, p99.9
  1.89 ms.
- **Resolution 8, 9, 10:** p99 1.49, 1.47 and 1.48 ms; server p99 0.20, 0.13 and 0.11 ms.
  Resolution 9 stays the default: 10 was faster on the server by about one histogram
  bucket, and no faster end to end.
- **The lock rule:** does not trigger. Without queries, the server's update p99 was
  1.27 ms; with them, 0.40 ms.

![Two panels of updates per second against time: at 1,280,000 updates/s the schedule, the sends and the replies coincide; at 2,560,000 the sends wander below the schedule](../bench/charts/phase0-schedule-vs-achieved.png)

*The load generator's schedule against what it sent and what was answered, per second: the
valid run with the lowest share sent at the highest step that kept up, and the invalid run
with the lowest share sent at the first step that did not. The vertical axis does not start
at zero. Drawn on 2026-12-22 by `bench/plot.py` from the run files.*

**What these numbers don't show:**

- Most of the 1.47 ms p99 is outside the server: the server's own p99 is 0.13 ms, and the
  generator sends 1.1 ms late at p99. On a busier machine, latency fell (a query p99 of
  0.58 ms at 640,000 updates/s). The likely reason is CPUs waking from idle; that is not
  reproduced.
- One process on one machine: no network, no replication, no sharding, no assignment tier.
  The CPUs are WSL's virtual CPUs, pinned with `taskset`, not dedicated cores.
- 1,280,000 updates/s means 128 updates per vehicle per second; it measures the index,
  not a realistic fleet.

## Phase 1: one replicated assignment shard (in progress)

**What was built so far:** `assignd`, one three-replica Raft group (etcd's raft library)
that decides vehicle assignments, with its WAL, snapshots and log compaction, proposals
batched into one Ready, and a failure test that kills the leader under load, sends every
acknowledged assignment again with its idempotency key (it must come back the same), and
checks the recorded run (`check/history`).

**Status:** not met. The failover target is met; the assignment target is not. The first
measurement, at commit 51ca73f, found a commit taking about 0.75 s even at 250 assigns a
second. The cause was that each replica synced its log once for every message it took
([#90](https://github.com/suryatejb/geodispatch/issues/90)), and
[#94](https://github.com/suryatejb/geodispatch/pull/94) fixed it. Measured again after the
fix (below), the median commit takes about 7 ms, and 250 assigns a second are under the
latency limit. At 500 a second, one run's assign p99 was over the 500 ms limit, and
another's was shown only as a lower bound, with no upper bound under the limit.

### Commit latency, assignments per second and snapshot time

**How it was measured:** an AI tool ran `bench/phase1.sh` once, from `main` at commit
3ff4576 (with the fix from #94), starting at 04:10 UTC on 2027-01-02. It ran eight
settings, proposal batching on and off at 250, 500, 1,000 and 2,000 assigns a second,
three runs each (24 runs, in rounds, one at a time). Each run was against a fresh
three-replica group at production's timing (100 ms tick, 10 election ticks), with 8,000
vehicles and at most 4,096 assigns in flight. Each run sent assigns for 70 s, open loop,
and measured the last 60. Each assign answered OK was followed by its ride's complete, so
the group committed about twice the assign rate. The replicas ran on CPUs 0–5 (two each)
and the generator on CPUs 6–9, under WSL on one laptop (13th Gen Intel Core i7-13620H, 16
virtual CPUs, 6.8 GiB of memory for WSL), over 127.0.0.1, with the replicas' logs on one
ext4 virtual disk. The call took 34 min 30 s, and the sleep check said VALID. Before the
runs, WSL had 6,407 MiB of memory available and a load average of 0.30. During them, the
AI tool did light work on Windows (git, GitHub issue comments, CI watches, editing notes)
and none in WSL. The rules, including what counts as a run, the latency limit and the
target, were written before the first measurement ([the
notes](notes/2026-12-24-phase-1-measurements-decided-before-the-runs.md)), and none was
changed for this one. The run files are in `bench/results/phase1`, with the summary
`bench/summarize_phase1.py` makes from them. 12 of the 24 runs count: every run with
batching, and none without it.

**The numbers** (medians of three runs; "≥" marks a lower bound: at least one run had an
assign still unanswered when it gave up, which the summary's rules count as a lower
bound):

| Setting | Assigns answered OK per second | Assign latency p50 / p99 / p99.9 | Commit latency p50 / p99 | Snapshots per run, time p50 / p99 |
|---|---|---|---|---|
| Batching on, 250/s | 250 | 7.2 / 44 / 270 ms | 6.7 / 20 ms | 3, 189 / 343 ms |
| Batching on, 500/s | 500 | ≥ 8.1 / ≥ 372 / ≥ 580 ms | 7.5 / 247 ms | 6, 410 / 682 ms |
| Batching on, 1,000/s | 1,000 | 8.7 / 1,362 / 1,763 ms | 8.1 / 1,172 ms | 8, 616 / 1,924 ms |
| Batching on, 2,000/s | 2,000 | ≥ 14 / ≥ 1,137 / ≥ 1,313 ms | 12 / 1,089 ms | 6, 579 / 1,365 ms |
| Batching off, every rate | not counted: every run ran out of free vehicles, as completes timed out; 135 to 226 answered OK a second | at 250/s, p50 about 2.0 s (not counted); at higher rates most assigns were refused at once, with no free vehicle | | |

- **Latency:** with batching, every run at 250 a second had its assign p99 under the
  limit (34, 44 and 119 ms). At 500 a second the three runs' assign p99s were 317 ms,
  372 ms (a lower bound, whose upper bound, the p99.9, was 580 ms) and 871 ms. So the
  highest rate under the limit is 250 a second, and the target (500 a second, every run's
  p99 under 500 ms) is not met. The median stayed low at every rate (assign p50 7 to 14
  ms); it is the tail that grows.
- **Snapshots and the tail:** at each rate, a run's commit p99 rose with its slowest
  snapshots. At 500 a second, the run with the 871 ms assign p99 had a snapshot p99 of
  1.36 s and a commit p99 of 593 ms; the run with 317 ms had 574 ms and 203 ms. A snapshot
  is taken on the replica's loop, which neither steps messages nor ticks meanwhile.
  Likely, not tested: those snapshots cause the tail. Nothing here lines the slow commits
  up with the snapshots. Each replica snapshots every 10,000 entries, and the state grows
  through a run (every idempotency key and ended assignment is kept for a day, by
  default), so a faster run takes more snapshots of a bigger state.
- **Assignments per second:** with batching, every rate up to 2,000 a second was
  answered, all of it, in every run. At 2,000 a second the runs now count: before the
  fix they ran out of free vehicles.
- **Without batching,** no run counted, not even at 250 a second. In each run at 250 a
  second, the leader's commit histogram counted 19,379 to 20,478 commits, over a window
  that includes the drain after the 60 s. Keeping up over the 60 s alone needs about
  30,000 (an assign and a complete for each). The median commit was 1.8 to 1.9 s (from
  the run files).
  The completes then passed their deadline, the vehicles stayed assigned, and the runs ran
  out of them. Before the fix, batching off counted at 250 a second, with a median commit
  of 0.91 s. #94 changed what batching off means: the waiting messages are now stepped
  together either way, and only proposals still go one to a turn. So the two are not
  comparable, and why it is now slower is not known yet (an issue follows this
  measurement).

![Two panels of commit latency against the rate sent, with batching on: p50 from 6.7 ms at 250/s to 12 ms at 2,000/s; p99 from 20 ms at 250/s to 247 ms at 500/s and about 1.1 to 1.2 s at 1,000 and 2,000/s; batching off has no point](../bench/charts/phase1-commit-latency.png)

*Commit latency on the leader. Drawn on 2027-01-02 by `bench/plot_phase1.py` from the
committed summary.*

![Assigns answered OK per second against the rate sent, on the dashed line where all sent were answered: batching on at 250 (solid, under the latency limit), 500, 1,000 and 2,000 (hollow, over it); batching off has no point](../bench/charts/phase1-assigns-per-second.png)

*Assignments answered per second; a hollow point is over the latency limit. Drawn on
2027-01-02 by `bench/plot_phase1.py` from the committed summary.*

![Two panels of assign latency against the rate sent, batching on: p50 from 7.2 ms at 250/s to 14 ms at 2,000/s; p99 on a log scale, 44 ms at 250/s under the 500 ms limit line, 372 ms at 500/s (hollow: one run was over), then about 1.1 to 1.4 s](../bench/charts/phase1-assign-latency.png)

*The latency-versus-rate curve, as far as runs counted; the summary lists the latency of
every run that did not count. Drawn on 2027-01-02 by `bench/plot_phase1.py` from the
committed summary.*

**What these numbers don't show:**

- Whether the snapshots cause the tail (above), and how much taking them off the loop
  would gain.
- Why batching off is now slower than before the fix.
- One group on one machine, as for the failover: no network between replicas, CPUs
  shared with the generator, and the three logs on one disk.
- The first measurement, at 51ca73f, is replaced here; its summary is kept in the
  evidence and in this file's history, and
  [#90](https://github.com/suryatejb/geodispatch/issues/90) gives what it found.

### Leader failover

**How it was measured:** an AI tool ran `bench/failover.sh` once; it ran the failure
test's good case ("leader killed") 10 times, one at a time, each against a fresh
three-replica group, from `main` at commit 708bc99, on 2027-01-01. The replicas ran at
production's timing: a 100 ms tick and 10 election ticks (etcd's raft then draws each
follower's election timeout between 1 and 2 s), batched as `assignd` runs by default
(inferred, not recorded: see below). Four clients sent assignments and completions
throughout; one follower was stopped while the leader compacted its log, so it had to
catch up from a snapshot when it restarted, and then the leader was killed with SIGKILL.
**Writable again** is the time from the kill to the end of the first write, started after
the kill, that the group answered with a result. A try not answered within 300 ms is given
up and sent to another replica, and that wait counts: it is what a client sees. The
replicas and the test ran on CPUs 0–7 of 16, on one machine under WSL, over 127.0.0.1,
with the sleep check (VALID) and nothing else running. The rules, including what counts as
a run, were written before the runs; they were revised during the reviews, after one trial
run's numbers had been seen, as [the
notes](notes/2027-01-01-the-failover-measured-at-productions-timing.md) record. The run
files are in `bench/results/phase1-failover`; `bench/summarize_failover.py` makes the
summary from them, and CI checks that the committed summary is what they give. That
committed copy was made again after the run: WSL's `/tmp`, which held the runner's clone,
was emptied before the runner's copy could be taken. So the AI tool copied the per-run
records saved in the evidence folder and ran `bench/summarize_failover.py` on them, as the
runner does. The summary it made is, line for line, the one the runner printed at the end
of the call ([the notes](notes/2027-01-01-the-failover-measured.md) say how).

**The numbers** (ms from the kill; all 10 runs count):

| | New leader's first line | Writable again | Every client writing again | Longest gap between answered writes |
|---|---|---|---|---|
| Median | 1,633 | 1,657 | 1,659 | 1,661 |
| Longest | 1,857 | 1,884 | 1,886 | 1,886 |

Every run was writable again within 2 s, between 1.31 and 1.88 s, so the target is met.
Almost all of the time is the election timeout: the first write was answered within 41 ms
of the new leader's first line in every run.

![Four rows of bars, one per client, from 2 s before the kill to 7 s after it: blue bars (answered) before the kill, orange bars (outcome unknown) from the kill until about 1.6 s, then blue again](../bench/charts/phase1-failover-timeline.png)

*The leader killed under load: each bar is one try of a call, coloured by what the client
learned, in run 8 (the lower of the two middle runs). Drawn on 2027-01-01 by
`bench/plot_failover.py` from the committed run files.*

![A rising step line of writes the group answered, from the follower's restart: a snapshot installed 0.33 s after the restart, the first write sent to it at 0.83 s and answered at 0.85 s](../bench/charts/phase1-snapshot-catch-up.png)

*The stopped follower catching up from a snapshot, in the same run. The follower answers
the write only once it has applied the entries before it, so the answer bounds when the
catch-up ended; the test sends that write some time after it sees the install. Drawn on
2027-01-01 by `bench/plot_failover.py` from the committed run files.*

**What these numbers don't show:**

- One group on one machine: no network between replicas, no second shard, no AWS. The
  CPUs are WSL's virtual CPUs, pinned with `taskset`.
- No install during the failover: the test kills the leader only after the restarted
  follower has installed its snapshot and answered a write, so these runs cannot show an
  install under way when the leader dies. On CI, snapshot installs in this same test
  stalled a replica's loop for up to 2.36 s
  ([#52](https://github.com/suryatejb/geodispatch/issues/52)); here the restarted
  follower's longest gap between two ticks was 124 to 134 ms, against a 100 ms tick (the
  killed leader's restart, which also installed a snapshot, had up to 136 ms; the stopped
  follower's first start, which installed none and ended before the kill, 101 to 103 ms). The snapshots' size is not recorded. A
  slower machine could bring those stalls back.
- The 10 runs do not record whether the replicas ran batched. The runner refuses the
  tests' switch that turns batching off, and the failure test checks, when each replica
  stops, that its flag and its start line say batched (for a replica whose output has
  its start line). So in a passing run, every replica whose check ran was batched; the
  replica that was never killed or restarted never reports, so its check is not known to have run. That is inferred
  from the test's code, not recorded
  ([#81](https://github.com/suryatejb/geodispatch/issues/81)).
- The time to the new leader's line is taken on the wall clock, the others on the
  monotonic clock ([#79](https://github.com/suryatejb/geodispatch/issues/79)).
- The terminal output that the outline pairs with the failover chart is not here yet: the
  tool for it waits for a decision on its self-test.
