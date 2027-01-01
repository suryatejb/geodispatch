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
  setting, then run 2, then run 3 (`bench/phase1.sh`). A call of `bench/phase1.sh` with
  setting-name prefixes is a trial: its runs are not taken in those rounds, so they go to
  a trials folder of their own, which is never copied into the repo, and a whole call
  makes every run itself.

## The latency limit (provisional)

The outline sets no latency bound for assignments, so the AI tool proposed one, and it
is provisional until I decide on it: **in every run, the generator's assign p99 under
500 ms** (`LATENCY_P99_LIMIT_MS` in `bench/summarize_phase1.py`).

500 ms is a round placeholder for me to decide on, not a figure the outline implies.
The AI tool's reasons for its size:
- An assign sits on a rider's request path: the rider waits for its answer.
- The outline's latency target on that path is the nearest-k query's: p99 under 20 ms.
  That is a read from one replica's memory. An assign is a write that a quorum of
  replicas must log and sync to disk before it is answered, so it needs a looser bound,
  by an order of magnitude or more.
- The outline's other time bound, the leader failover's (a shard writable again within
  2 s), is a recovery time, not a steady-state latency, so it does not set this bound.
  500 ms is only chosen to be well under it, so that a normal assign is never mistaken
  for a stalled shard.
- It is a p99, not a median, so a slow tail fails it as well as a slow middle.
- A p99 that is only a lower bound (from a run with censored assigns, or one that reads
  the generator's histogram top) does not meet it, unless the run's own figures bound it
  from above under the limit (below). That is the stricter reading of "stays under". The
  AI tool proposed it, and I kept it, with the 500 ms limit as provisional, on
  2026-12-31.

The AI tool proposed the limit after the two trial runs above had been seen (their
latency is quoted below). The limit was not fitted to them: at the trials' latency, the
rate without batching may not meet it at all (anticipated, not yet encountered).

The latency is assignload's: from each assign's scheduled send time to its answer, so a
backlog in the generator or the server counts (open loop).

What I expect, anticipated, not yet encountered: without batching, the limit may stop
the rate low or at the lowest rate tried. The two trial runs above (not measurements,
and with other tests running; on my laptop, WSL 2, 16 virtual CPUs, one shared virtual
disk) answered in 0.83 to 0.89 s at the median at 200 assigns per second.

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
- the server reported commit times;
- the memory figure `bench/phase1.sh` checked before the run came from the machine
  (`/proc/meminfo`), not from the tests' hook (`runN.memory`). This rule was added on
  2027-01-01, before any measurement ([its notes](2027-01-01-the-phase-1-runner-records-where-its-memory-figure-came-from.md)).

A setting is reported only if all three of its runs count. No setting is reported if the
runs come from more than one commit, or from more than one machine set-up (the kernel,
the CPU model, the CPU count or the memory, as each run recorded them): their medians
would mix commits or machines. Every run is made at most once per commit in its folder
(once as a trial, and once in the records, which only a whole call makes), never again:
`bench/phase1.sh` records how each ended before and after it runs, and a later call skips
every run recorded in its folder. A run that left no result, was invalid,
did not end cleanly or was cut off stays recorded as it is, and is listed in the summary
with its reason and, if it has a result, the assigns per second and the assign p50 and
p99 it measured, marked as not counted. A censored assign (sent and never answered, or
never sent) is recorded with the time it had waited when the run gave up on it, so where
a run has any, counted or not, its assign p50, p99 and p99.9 are lower bounds and are
marked "≥". A value past the generator's histogram is recorded at its top (60 s); that
keeps the order of values, so only a quantile that reads the top is a lower bound because
of it. A counted run can have censored assigns: up to 1% of its schedule can be left
unsent (and none of its sent assigns unanswered). Its p99 then counts as under the
latency limit only if its p99.9 is under it and at most 0.9% of its measured assigns are
censored. The uncensored values are exact, and at least 99.9% of the recorded values are
at or under the p99.9, so with at most 0.9% censored, at least 99% of the true values are
at or under the p99.9: it bounds the true p99 from above. Otherwise the p99 is not shown
to be under the limit, even if the lower bound is under it. The counted runs of a setting that is not reported are listed
with their p50 and p99 too, unless the runs come from more than one commit or machine
set-up: their numbers can't be read together, and the summary says why it does not list
them; `summary.json` then leaves them out too, marking each setting's as left out. The
figures of runs that did not count stay in the problems, each then labelled with the
commit and machine set-up it was measured on. A setting not reported because the runs come from more than one commit or machine
set-up says so, in its row and where the highest rate stops. Beside the committed
results, `attempts.md` lists, one line per commit, every attempt recorded in the
evidence folder the call used, in the order they started, with how many of its runs
count and the target's verdict, and marks the one reported. It and the summary say which
folder that was: the default one, or one set by `PHASE1_EVIDENCE`, for the script's
tests, whose runs are not a measurement. The measurements use the default folder, and
their list and summary must say so (added with the memory rule). An attempt's runs share
one Go set-up (as far as the recorded settings show), which the summary records (added
with it too); a change made during a run and undone before its end is not seen.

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
  run that did not count, a p99 not under the limit, or a p99 that is only a lower
  bound, with no upper bound under the limit (above). A rate above it that counted
  is in the table, marked as over the limit or not; a run that did not count is listed
  with what it measured, marked as not counted;
- assign latency from its scheduled send time, p50, p99 and p99.9, as the generator saw
  it, and whether every run's p99 was under the limit. Every setting whose runs all
  counted is in the table, under the limit or not; each run that did not count is
  listed with its assign p50 and p99, marked as not counted, and each counted run of a
  setting not reported with its own: together they are the whole latency-versus-rate
  curve. The charts draw each mode's line up to the first rate where
  a run did not count, and draw hollow the points at which a run's p99 was not shown to
  be under the limit: over it, or only a lower bound (a median can be under it while one
  run was over). The assign-latency chart's caption names the points drawn at a lower
  bound. Every point after the first
  hollow one is above the figure too;
- commit latency, p50 and p99, from the leader's own histogram: from the call's proposal
  to its result, so the wait to be taken, the commit by a quorum's log writes and syncs,
  and the apply;
- snapshots taken by the leader, and their time, p50 and p99, from its histogram. The
  summary gives the fewest and the most snapshots a run of a reported setting took, and
  names each setting with a run that took none or reported no snapshot histogram (it
  gives no snapshot time). Anticipated, not yet
  encountered: a run takes from a few snapshots (at 250 a second) to about 30 (at 2,000 a
  second without batching), and with batching, several commands may share one log entry,
  so a run at 250 a second may take none. With few snapshots, the p99 is in effect the
  slowest one's bucket.

The server's histograms cover more than the 60 s window: from the end of the warm-up
until the generator's last read, after its drain and the rides' completes.

The target is met if, with batching on at 500 assigns per second, every one of the three
runs has at least 99% of them answered OK in the window (495 a second), and its assign
p99 under the latency limit. The AI tool added the latency limit to the target too, so
that the target and the throughput figure keep to the same bound. When the target is not
met, the summary says why: each run that misses it, by its number, and how; when it is not
reported, the setting's reason. Batching off is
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
