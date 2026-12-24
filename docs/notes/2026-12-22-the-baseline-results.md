## 2026-12-22: the baseline, results

### Runs that don't count

Of the first 22 runs, from 09:15 UTC, only the first is in the results. From the second
on, each result named the server's commit "with uncommitted changes". The runner wrote its
result files into `bench/results`, inside the repo, and rebuilt `indexd` before each run,
and Go counts untracked files as uncommitted changes. So none of those runs could show which code
produced it (see the lesson
[Result files made every build look uncommitted](../lessons-learned.md#result-files-made-every-build-look-uncommitted)).
A first verdict on the profiling overhead, from six of those runs, is withdrawn with them.

A run built from a separate copy of the commit, made to avoid this, carried no commit at
all, because the copy had no git history. A last run, at 09:54, was marked uncommitted for
another reason: the AI tool running the baseline edited a file in the repo while it ran,
and the next build caught the change. Only the server's commit carried the mark, not the
generator's, because the two are built one after the other.

Since then:

- the results stay outside the repo while the runs go on, and are copied in after a full
  run;
- `baseline.sh` refuses to start on a tree that isn't clean, and stops if the tree or the
  commit changes during the runs;
- after each run, and before reusing a saved run, it checks that the generator and the
  server name the same clean commit, without fault injection. A run that fails this is set
  aside as evidence, and the script stops;
- `summarize.py` refuses to summarise a result that fails the same check.

The 23 runs set aside (the 21 mislabelled, the one without a commit and the one dirtied
during the runs) are in my evidence folder (`evidence/2026-12-22/baseline-dirty-label`).

**What the results come from.** 64 runs over 22 settings, built from five commits:
`e07b338`, `d938d15`, `fcb33bd`, `20ffc7a` and `1a1849f`. Between those commits, nothing changed in
`cmd/`, `internal/`, `api/`, `go.mod`, `go.sum` or `tools/loadtest.sh`, which the script
checks before it reuses a run.

### A change to how the lock rule is read

While fixing the runner, I found that `summarize.py` would have called the lock rule
inconclusive in exactly the case its first condition is meant to catch. A run that sends
less than 99% of its updates is invalid, and the code required three valid runs on each
side before it looked at either condition. The order is now:

1. held-back updates on either side make the rule inconclusive, as decided on 2026-12-21;
2. condition 1 reads the share of updates sent from every run, valid or not;
3. condition 2, which reads the server's times, needs three valid runs on each side and
   5,000 update calls in every run.

The conditions themselves, as written on 2026-12-21, are unchanged. The change was made
when the first clean lock-rule runs were already saved; all of them sent every update and
none held updates back, so it does not alter their verdict. `bench/test_summarize.py` now tests both conditions and every way the
rule can be inconclusive, and each of those tests was shown to fail with its fault planted
(`evidence/2026-12-22/proofs-pr5`).

### Every setting

All settings had three valid runs, except the single run of `overhead-4cpu-queries-noprof`
(valid) and the last update-rate step (one of three valid). Latencies are medians of the
valid runs; the generator's lag is the median of every run. The full tables are in
[`bench/results/phase0/summary.md`](../../bench/results/phase0/summary.md), generated from the
run files beside it. The common settings: 70 s runs, the first 10 s a warm-up; 10,000
vehicles; updates in batches of 100; evenly spaced arrivals unless stated; at most 256
calls in flight per stream; `indexd` on CPUs 0–3 (0–1 where stated) and the generator on
CPUs 4–7 of 16, under WSL, over 127.0.0.1. These are the virtual CPUs of WSL's VM, pinned
with `taskset`; WSL reports two threads per core, and CPUs 0 and 1 are the two threads of
one core, so "2 CPUs" is one core with both its threads, and "4 CPUs" two cores. Times in
ms. The server's times are estimated within histogram buckets about 19% wide.

**Profiling overhead: small.** The mutex profile changed no server p99 by more than
0.012 ms (limit 0.1 ms), less than the width of a histogram bucket: on 2 CPUs, updates 0.40 with it and 0.40 without, queries 0.12 and
0.13; on 4 CPUs, updates 0.39 and 0.40, queries 0.15 and 0.15.

**The lock rule: does not trigger, on either CPU setting.** At 10,000 updates/s with the
mutex profile on, every run sent all of its updates (condition 1 not met), and no run hit
the in-flight limit or had fewer than 6,000 update calls.

| Server CPUs | Server update p99 without queries | With queries | Ratio | Generator p99 without / with |
|---|---|---|---|---|
| 2 | 1.27 | 0.40 | 0.31 | 4.89 / 1.64 |
| 4 | 1.28 | 0.40 | 0.31 | 4.92 / 1.67 |

Updates were *slower* without queries, so the ratio is 0.31, not above 3. That side is
inflated by the light-load effect described below, so the ratio is not a clean comparison.
The firm reason is the floor: with queries, the update p99 was 0.40 ms, far below 5 ms.
The single read-write lock stays, and these numbers are the reason.

**Nearest-k latency by k,** at 2,000 queries/s with 10,000 updates/s, from each request's
scheduled time:

| k | p50 | p99 | p99.9 | Server p99 |
|---|---|---|---|---|
| 1 | 0.68 | 1.46 | 1.77 | 0.08 |
| 5 | 0.70 | 1.47 | 1.74 | 0.10 |
| 10 | 0.71 | 1.47 | 1.82 | 0.13 |
| 50 | 0.78 | 1.55 | 1.93 | 0.32 |

The server's own p99 grows with k (0.08 to 0.32 ms; the three runs of k = 50 lie at 0.31
to 0.32). The generator's p99 moves less: 1.44–1.46 ms over the three runs at k = 1,
1.54–1.55 at k = 50. Most of it is outside the server (see below).

**Other settings at k = 10:**

- without updates: p99 1.39, p99.9 1.60, server p99 0.05;
- Poisson arrivals: p99 1.48, p99.9 1.89, server p99 0.14;
- resolution 8: p99 1.49, server p99 0.20 (runs 0.19–0.21); resolution 10: p99 1.48,
  server p99 0.11 (0.10–0.12), against 0.13 (0.13–0.16) at 9. At the generator, 9 and 10
  overlap (1.46–1.49 and 1.47–1.49 ms). Resolution 9 stays the default: 10 was faster on
  the server by about one histogram bucket and no faster end to end, and its cells cover
  a seventh of the area, so a search in a sparse area needs more rings of cells (reasoned,
  not measured here).

**Update throughput.** The update rate doubled from 20,000 updates/s until a step failed:

| Updates/s asked | Valid runs | Applied/s | Server update p99 | Query p99 | Generator lag p99 |
|---|---|---|---|---|---|
| 10,000 | 3 of 3 | 10,000 | 0.41 | 1.47 | 1.17 |
| 320,000 | 3 of 3 | 319,998 | 0.39 | 1.47 | 1.17 |
| 640,000 | 3 of 3 | 639,998 | 0.27 | 0.58 | 0.17 |
| 1,280,000 | 3 of 3 | 1,279,987 | 0.40 | 0.78 | 0.21 |
| 2,560,000 | 1 of 3 | 1,919,466 | 25.9 | 7.38 | 608 (all three runs) |

The highest rate kept up with is **1,280,000 updates/s** (12,800 calls/s of 100), on 4
CPUs, with 2,000 queries/s alongside. At 2,560,000, the runs sent 98.99%, 96.42% and 99.05% of
their schedule (rounded down; the latencies and applied updates in the table are the one
valid run's). The evidence points to the server as the limit rather than the generator:
the update stream hit its in-flight limit about 1.36 million times per run, the server's
own update p99 rose to 26 ms, and the generator's query lag stayed at 1.0 ms. The
generator's CPU use was not measured on its own. The generator sent about 25,300 calls/s,
about 2.53 million updates/s, and each was answered OK. The server's counters show about a
quarter of the updates dropped as older than the vehicle's last `seq` (37.6 million of
152.6 million in run 1). At 256 updates per vehicle per second, with up to 256 calls in
flight, batches likely overtook each other on the way; that is not shown directly. A fleet of 10,000 sends 10,000 updates/s; this rate is a measure of the index, not
a realistic load.

### Most of the latency at light load is outside the server

At the headline setting, the generator measures a query p99 of 1.47 ms, but the server's
own p99 is 0.13 ms, and the generator's lag (how late a request leaves against its
schedule) is 1.12 ms at p99. When the machine is busier, all of these fall: at 640,000
updates/s the query p99 is 0.58 ms and the lag 0.17 ms. Without queries, updates are slower
than with them: the server's update p50 is 0.73 ms against 0.13 ms.

**Likely explanation, not reproduced:** on a lightly loaded machine, CPUs go idle between
requests, and waking a thread on an idle CPU (here under WSL's virtual machine) takes
around a millisecond. A busier machine keeps its CPUs awake. I have not measured wake-up
times or changed the power settings to test this. What it means for the numbers: at light
load, the measured p99 is mostly this effect and the generator's own lag, not the index,
and that is the regime of the outline's 2,000 queries/s.

### Proposed revised targets

The outline asks for the section 2 targets to be revised after Phase 0. These are
proposals; the outline stays as it is until I approve them.

| Area | Now | Proposed | Why |
|---|---|---|---|
| Location updates | 10,000 updates/s | Unchanged: 10,000 updates/s, plus: the index tier keeps up with 100,000 updates/s | One process kept up with 1,280,000 updates/s, 128 times the fleet's rate. 10 times the fleet's rate leaves room for replication, sharding and the network, none of which is measured yet |
| Nearest-k query | p99 under 20 ms, p99.9 under 50 ms at 2,000 queries/s | p99 under 10 ms, p99.9 under 25 ms at 2,000 queries/s, end to end through the gateway | One process gave p99 1.47 ms and p99.9 1.82 ms, of which the server's own p99 was 0.13 ms. The gateway hop, the fan-out across shards and the network between AZs (about 1–2 ms a round trip, anticipated, not yet measured) are still to come. Halving the targets keeps a margin for them; anything tighter would be a guess |
| Assignment, failover, AZ loss, split, upgrade | as in the outline | Unchanged | Phase 0 measured none of them |

### Changes to the plan

- **The update-rate steps** were planned to double until a step failed. The script first
  had a fixed list that ended at 1,280,000 updates/s, which the server still kept up with.
  It now doubles up to a cap of 40,960,000 updates/s, to stay bounded; the steps stopped
  at 2,560,000. The added step ran at `1a1849f`, with the same code.
- **The 4-CPU overhead check** compares run 1 with run 1, as planned (one run without the
  profile). Both runs were valid.

