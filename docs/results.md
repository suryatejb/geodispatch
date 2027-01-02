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
| 1 | 500 and 1,000 assignments/s answered with batching, but with an assign p99 of at least 1.55 s and 1.80 s (median of three runs); commit p50 0.75 s already at 250/s | Three replicas and one generator, local (WSL), CPUs 0–9 | 500 assignments/s with every run's assign p99 under 500 ms (a provisional limit): not met |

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

**Status:** not met. The failover target is met; the assignment target is not: the group
answered 500 assignments a second, but far too slowly, with an assign p99 of at least 1.55 s
against the 500 ms limit (below). Why a commit takes about 0.75 s even at 250 a second is
not known yet ([#90](https://github.com/suryatejb/geodispatch/issues/90)).

### Commit latency, assignments per second and snapshot time

**How it was measured:** an AI tool ran `bench/phase1.sh` once, from `main` at commit
51ca73f, starting at 23:57 UTC on 2027-01-01. It ran eight settings, proposal batching on
and off at 250, 500, 1,000 and 2,000 assigns a second, three runs each (24 runs, in
rounds, one at a time), each against a fresh three-replica group at production's timing
(100 ms tick, 10 election ticks), with 8,000 vehicles and at most 4,096 assigns in flight.
Each run sent assigns for 70 s, open loop, and measured the last 60; each assign answered
OK was followed by its ride's complete, so the group committed about twice the assign
rate. The replicas ran on CPUs 0–5 (two each) and the generator on CPUs 6–9, under WSL on
one laptop (13th Gen Intel Core i7-13620H, 16 virtual CPUs, 6.8 GiB of memory for WSL),
over 127.0.0.1, with the replicas' logs on one ext4 virtual disk. The sleep check said
VALID. Before the runs, WSL had 6,426 MiB of memory available and a load average of 0.07;
during them, the AI tool did light work on Windows (git, CI watches, and one two-second
Python test), and none in WSL. The rules, including what counts as a run, the latency
limit and the target, were written before the runs ([the
notes](notes/2026-12-24-phase-1-measurements-decided-before-the-runs.md)). The run files
are in `bench/results/phase1`, with the summary `bench/summarize_phase1.py` makes from
them; 12 of the 24 runs count.

**The numbers** (medians of three runs; "≥" marks a lower bound: at least one run had one
assign still unanswered when it gave up, which the summary's rules count as a lower
bound):

| Setting | Assigns answered OK per second | Assign latency p50 / p99 / p99.9 | Commit latency p50 / p99 | Snapshots per run, time p50 / p99 |
|---|---|---|---|---|
| Batching on, 250/s | 250 | ≥ 0.73 / ≥ 0.98 / ≥ 1.01 s | 0.75 / 0.98 s | 3, 189 / 288 ms |
| Batching on, 500/s | 500 | ≥ 0.95 / ≥ 1.55 / ≥ 1.61 s | 0.94 / 1.55 s | 6, 290 / 485 ms |
| Batching on, 1,000/s | 1,000 | ≥ 1.15 / ≥ 1.80 / ≥ 1.86 s | 1.13 / 1.91 s | 8, 410 / 577 ms |
| Batching on, 2,000/s | not counted: 1,855 to 1,955 answered OK a second, but every run ran out of free vehicles | p50 ≥ 1.50 to ≥ 1.53 s, p99 ≥ 2.18 to ≥ 2.33 s (not counted) | | |
| Batching off, 250/s | 250 | ≥ 0.89 / ≥ 1.32 / ≥ 1.34 s | 0.91 / 1.25 s | 3, 189 / 288 ms |
| Batching off, 500/s | not counted: completes timed out, so vehicles were never freed; 69 to 182 answered OK a second | p99 3.27 to ≥ 3.36 s (not counted) | | |
| Batching off, 1,000/s and 2,000/s | not counted: no assign answered OK in the window; every one answered found no free vehicle | | | |

- **Assignments per second:** with batching, every rate up to 1,000 a second was
  answered, all of it, in every run. At 2,000 a second the runs did not count, because
  some assigns found no free vehicle. Likely (from Little's law, not tested): each vehicle
  is busy from its assign until its complete is answered, so at 2,000 rides a second and
  about 1.5 s for each of the two at the median, about 6,000 vehicles are busy on average,
  and with the tails (up to 2.3 s at p99) more than that: too close to the 8,000 there are. Without
  batching, 500 a second was already too much: the completes waited past their deadline,
  the vehicles stayed assigned, and the run ran out of them.
- **Latency:** no setting kept the assign p99 under the 500 ms limit, not even 250 a
  second, so the throughput figure under the limit is none of the rates, with batching or
  without, and the target (500 a second, every run's p99 under 500 ms) is not met. At
  250 a second, over the first ten seconds or so of every run, fewer assigns were answered
  than sent: about 180 fewer in all with batching (180 to 189) and about 220 without (216
  to 235), most of it in the first five or six seconds, close to the rate times the median
  latency. After that the answers kept pace with the sends, so the number waiting, once
  built up, stayed level through the measured window (the last 60 of the 70 s). So the
  latency rose during that warm-up and then held at about 0.75 s a commit, although the
  group kept up with the rate: that is inferred from these counts (Little's law), not
  measured as a time series.
- **Batching** made commits faster at 250 a second (0.75 s against 0.91 s at the median,
  0.98 s against 1.25 s at p99). With it, every rate up to 1,000 a second counted; without
  it, 500 a second already did not.
- **Snapshot time** rose with the state's size: each replica snapshots every 10,000
  entries, and the state grows through a run (about 0.7 MB per 1,000 entries: every
  idempotency key and ended assignment is kept for a day, by default), so a faster run takes more snapshots of a bigger state: a
  median p99 of 577 ms at 1,000 a second (684 ms in one run), with snapshots of up to 65 MB.
  A snapshot is taken on the replica's loop, which neither ticks nor answers meanwhile. The
  longest gaps between two ticks, with batching, were 434 ms at 250 a second, 573 ms at 500,
  784 ms at 1,000 and 1.65 s at 2,000. Likely, not tested, the snapshots cause some of them:
  nothing here lines the gaps up with the snapshots, the 434 ms gap at 250 a second is longer
  than any snapshot the leader recorded there, and the 2,000 a second gap is twice the
  1,000 a second one with snapshots of about the same size.

![Two panels of commit latency against the rate sent: batching on rises from 0.75 s at 250/s to 1.13 s at 1,000/s at p50, and from 0.98 s to 1.91 s at p99; batching off is one point at 250/s, above it](../bench/charts/phase1-commit-latency.png)

*Commit latency on the leader. Drawn on 2027-01-02 by `bench/plot_phase1.py` from the
committed summary.*

![Assigns answered OK per second against the rate sent, on the dashed line where all sent were answered: batching on at 250, 500 and 1,000, all hollow (over the latency limit); batching off only at 250, hollow](../bench/charts/phase1-assigns-per-second.png)

*Assignments answered per second; a hollow point is over the latency limit. Drawn on
2027-01-02 by `bench/plot_phase1.py` from the committed summary.*

![Two panels of assign latency against the rate sent, on a log scale: every point above 500 ms, the limit drawn as a line on the p99 panel, batching on rising from about 0.73 s to 1.15 s at p50 and 0.98 s to 1.80 s at p99](../bench/charts/phase1-assign-latency.png)

*The latency-versus-rate curve, as far as runs counted; the summary lists the latency of
every run that did not count. Drawn on 2027-01-02 by `bench/plot_phase1.py` from the
committed summary.*

**What these numbers don't show:**

- Why a commit takes about 0.75 s. The disk is not the likely cause: on the same virtual
  disk, an `fsync` after each 4 KiB write took 0.74 ms at the median and 1.43 ms at the most, in
  100 tries one after another on an otherwise idle machine (a check the AI tool ran after
  the runs, not part of the measurement), and no replica logged a log write and sync slower
  than a tick (100 ms) in any of the 24 runs. But three replicas syncing at once, with
  snapshots written beside them, were not measured, so syncs of tens of milliseconds under
  the runs' own load are not ruled out. The snapshots come once every 10,000 entries, so
  they are unlikely to make the median. The cause is being looked for in [#90](https://github.com/suryatejb/geodispatch/issues/90); until
  it is found, these numbers are what the code does on this machine, not what a Raft
  group can do.
- One group on one machine, as for the failover: no network between replicas, CPUs
  shared with the generator, and the three logs on one disk.
- How the rate without batching behaves between 250 and 500 a second.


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
