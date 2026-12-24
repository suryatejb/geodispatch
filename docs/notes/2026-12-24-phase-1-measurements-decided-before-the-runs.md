# Phase 1 measurements, decided before the runs (2026-12-24)

An AI tool chose these settings and rules, wrote the scripts and these notes, and made no
measurement with them yet; it ran only two trial runs of `tools/assigntest.sh` to check
the script, described below. I have not reviewed any of it. They are written down before the runs,
as Phase 0's were, so that the results can't shape the rules.

The outline's Phase 1 asks to measure commit latency with and without batching,
assignments per second, and snapshot time. The target is 500 assignments per second.

## What runs

- One three-replica `assignd` group on my laptop, started fresh for each run, each
  replica on two CPUs of its own (0-1, 2-3, 4-5), and `cmd/assignload` on CPUs 6-9
  (`tools/assigntest.sh`, given those CPUs by `bench/phase1.sh`). Each replica's log is
  on the Linux file system of WSL 2, an ext4 virtual disk on the laptop's NVMe SSD, and it
  syncs every write. `tools/assigntest.sh` accepts only that kind of disk for the data
  directories (`ext4`, as `findmnt` names it), since a tmpfs or a Windows drive would
  give other sync costs, and records it in each result's note, with the kernel, the CPU
  model and the memory. Before the generator starts, it checks that every replica's
  server info names its own CPU list, GOMAXPROCS 2 and the same settings as the others.
  The CPUs are WSL 2's virtual CPUs, so two of them may share a physical core. Nothing else heavy should run during the measurements;
  the script does not check that, but it logs the load average before each run.
- The replicas run at the production settings: a 100 ms tick, an election timeout of 10
  ticks, a snapshot every 10,000 entries and 5,000 entries kept. Only `-batch` changes.
  That switch comes with the batching pull request (#29), not yet on main, so the runs
  wait for it; the scripts and these rules come first, so that they are fixed before
  any number is seen. The runs are made only from main: `bench/phase1.sh` refuses a
  commit that origin/main does not contain, and holds a lock, one per machine, so that
  no second call runs beside it.
- assignload sends assigns at 250, 500, 1,000 and 2,000 per second, evenly spaced, to
  the leader, over 8,000 vehicles, with at most 4,096 in flight. Each assign answered OK
  is followed by its ride's complete, so each ride is two commands to the group.
- Those two limits are set so that the generator is not what stops a run. The AI tool
  ran two trial runs of `tools/assigntest.sh`, built from this pull request's branch (main's `assignd`
  and `assignload`, without batching), at 200 assigns per second for 20 s, while other
  tests ran on the same laptop, answered in 0.89 s and 0.83 s at the median (p90 0.97 s
  and 0.89 s). They are checks of the script, not measurements; their output is in my
  evidence folder. By Little's law, at 2,000 per second, 4,096 in flight allows about 2 s
  per assign, and 8,000 vehicles about 4 s per ride (its assign, then its complete). The
  earlier 256 in flight would have capped the rate near 290 per second at that latency,
  and 2,000 vehicles near 1,100. Registering 8,000 vehicles should take about 25 s before
  each run, from about 6 s for 2,000 in the trials (anticipated, not yet encountered),
  inside assignload's two minutes for it.
- A run counts if nearly every assign is sent and answered OK, within assignload's own
  request timeout. That is a looser rule than 256 in flight gave, chosen by the AI tool
  so that the server, not the generator, sets the limit.
- I kept 4,096 in flight and 8,000 vehicles, and added a latency limit: the throughput
  figure is the highest rate at which every run counts and every run's assign p99 stays
  under a bound.
- Each run is 70 s: a 10 s warm-up, then a 60 s window. Each setting (batching on or
  off, at each rate) runs three times, with seeds 1, 2 and 3, in rounds: run 1 of every
  setting, then run 2, then run 3 (`bench/phase1.sh`).

## The latency limit (provisional)

The outline sets no latency bound for assignments, so the AI tool proposed one, and it
is provisional until I decide on it: **in every run, the generator's assign p99 under
500 ms** (`LATENCY_P99_LIMIT_MS` in `bench/summarize_phase1.py`).

Why 500 ms:
- An assign sits on a rider's request path: the rider waits for its answer.
- The outline's one time bound on that path is the leader failover's: a shard writable
  again within 2 s.
- A quarter of that leaves room for a failover, or a client's retry, inside the same
  2 s, while a normal assign is still answered well inside it.
- It is a p99, not a median, so a slow tail fails it as well as a slow middle.

The latency is assignload's: from each assign's scheduled send time to its answer, so a
backlog in the generator or the server counts (open loop).

What I expect, anticipated, not yet encountered: without batching, the limit may stop
the rate low or at the lowest rate tried. The two trial runs above (not measurements,
and with other tests running) answered in 0.83 to 0.89 s at the median at 200 assigns
per second.

## What counts

A run counts only if (`bench/summarize_phase1.py`, tested in
`bench/test_summarize_phase1.py`):

- it is valid by assignload's own rules: the election check ran and found no election,
  and the server reported its Assign times, with the rest of its rules;
- `tools/assigntest.sh` ended cleanly: every replica was still running at the end and
  stopped cleanly (`runN.status` says `exit 0`);
- both programs were built from one clean commit, without fault injection, and it is the
  commit `bench/phase1.sh` started from; every run of the summary comes from that one
  commit;
- the replica's server info gives the setting's batching mode and the production
  settings above, and the result's configuration is the setting's;
- the target replica ran on one of the three replicas' CPU lists with GOMAXPROCS 2, and
  the generator on CPUs 6-9;
- the replicas' data directories were on an ext4 disk;
- the target led at both ends of the window (its `geodispatch_raft_is_leader` was 1 at
  the start and at the end), so its histograms are a leader's;
- the server reported commit times.

A setting is reported only if all three of its runs count. Every run is made once, never
again at the same commit: `bench/phase1.sh` records how each ended before and after it
runs, and a later call skips every recorded run. A run that left no result, was invalid,
did not end cleanly or was cut off stays recorded as it is, and is listed in the summary
with its reason and, if it has a result, the assigns per second it measured, marked as
not counted.

## What is reported

For each setting, the medians of its three runs:

- assignments per second: the assigns scheduled in the window and answered OK, divided
  by its 60 s. (assignload's per-second counts by arrival are not used: the replies of
  the drain, after the window, all land in its last second.) Since a run counts only if
  nearly all it sent was answered, this is close to the rate sent whenever it is
  reported. The throughput figure is therefore the highest rate at which every run
  counts and every run's assign p99 is under the latency limit, at that rate and every
  lower one, for batching on and off. If that is the highest rate tried, the summary
  says "at least". Otherwise it names the next rate up and what stopped it there: a
  run that did not count, or a p99 not under the limit. The rates above it show what
  their runs measured, marked as not counted;
- assign latency from its scheduled send time, p50, p99 and p99.9, as the generator saw
  it, and whether every run's p99 was under the limit. Every setting whose runs all
  counted is in the table and on the assign-latency chart, under the limit or not, so
  together they are the whole latency-versus-rate curve;
- commit latency, p50 and p99, from the leader's own histogram: from the call's proposal
  to its result, so the wait to be taken, the commit by a quorum's log writes and syncs,
  and the apply;
- snapshots taken by the leader, and their time, p50 and p99, from its histogram. A run
  takes from a few snapshots (at 250 a second) to about 30 (at 2,000 a second without
  batching), so the p99 is in effect the slowest one's bucket.

The server's histograms cover more than the 60 s window: from the end of the warm-up
until the generator's last read, after its drain and the rides' completes.

The target is met if, with batching on at 500 assigns per second, every one of the three
runs has at least 99% of them answered OK in the window (495 a second), and its assign
p99 under the latency limit. The AI tool added the latency limit to the target too, so
that the target and the throughput figure keep to the same bound. Batching off is
compared at each rate, by the same figures; there is no pass or fail for the comparison.
The target and the highest rate are separate rules: the target can be met while a lower
rate did not count (the highest rate is then "none of the rates" or lower), and the
summary prints both as they come out.

The histograms' quantiles are bucket estimates: the summary gives the estimate, and the
result files keep the bounds of the bucket each quantile falls in. A quantile past the
last bucket has no upper bound; its estimate is only a lower bound, and the summary
marks it with "≥".

## Not measured here

One machine, so no network between replicas: each message goes over 127.0.0.1. One
shard. The three replicas and the generator share the laptop's CPUs, pinned apart. All
three replicas' logs sync to one shared virtual disk, so their syncs compete; the
laptop's disk and WSL 2's virtual disk set the sync time, which the
[sync benchmark](2026-12-24-a-log-sync-benchmark.md) measured on the same machine. The
summary and the three charts (commit latency, assignments per second, assign latency)
repeat these limits beside the numbers.
