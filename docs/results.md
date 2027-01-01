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
