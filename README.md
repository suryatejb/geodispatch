# GeoDispatch

[![CI](https://github.com/suryatejb/geodispatch/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/suryatejb/geodispatch/actions/workflows/ci.yml)

**A sharded, Raft-replicated, real-time dispatch service in Go**, which answers two
questions in milliseconds: *which available vehicles are nearest to this point?* and
*assign one of them to this rider, exactly once.* It is the online companion of
[GeoPulse](https://github.com/suryatejb/geopulse), the asynchronous ingest and analytics
path.

**Status:** Phase 0 of 10 (skeleton and baseline) is done: built, measured, and its
revised targets approved. Phase 1 (one Raft group of the assignment tier) is built and
measured, but not met. The merged parts are the assignment state machine, the replicated
log, the replica process with batched proposals, the linearizability and TLA+ checks, the
failure test, the measurement scripts with their rules, and a short end-to-end test of
assignments in CI. A leader killed under load is writable again within 2 s (the target),
and, since the fix for slow commits ([#90](https://github.com/suryatejb/geodispatch/issues/90)),
a median commit takes about 7 ms. With batching, 250 assignments a second are under the
latency limit, but the assignment target (500/s with every run's assign p99 under 500 ms)
is not met: at 500/s one run's p99 was 871 ms. Everything so far ran on one
machine, under WSL, over 127.0.0.1. Nothing has run on AWS yet.

**Stack:** Go, gRPC and protobuf (`buf`), H3, HdrHistogram, Prometheus metrics, etcd's
Raft library, Porcupine, TLA+ and TLC. Planned: Kubernetes, Terraform and AWS.

## Highlights so far

All of these ran locally, on one machine under WSL.

- **An open-loop load generator** that measures each request from the time it was due, so
  a stalled server shows in the numbers: a planted 200 ms pause every 5 s raised the p99
  from 1.7 ms to 155 ms, close to the 150 ms predicted.
- **A nearest-k index on H3**, checked against brute force at three resolutions, in
  cities, around a pentagon, at the date line and at the pole.
- **A baseline of 64 runs**, judged by rules written down before the runs (one amended
  after the first runs, as the notes record), with every run traceable to a clean commit: nearest-k p99 1.47 ms at 2,000 queries/s, and one process
  keeping up with 1,280,000 updates/s.
- **Every check shown to fail on a planted fault** first, with the output kept.

![Grouped bars of FindNearest p50, p99 and p99.9 for k = 1, 5, 10 and 50; all p99 values lie between 1.46 and 1.55 ms](bench/charts/phase0-latency-by-k.png)

*Phase 0 baseline: nearest-k latency by k, measured from each request's scheduled time, at
2,000 queries/s with 10,000 updates/s, one process on 4 CPUs (local, WSL). Drawn on
2026-12-22 by `bench/plot.py` from the saved run files.*

## Architecture

Two tiers with two sharding schemes. The **index tier** is soft state, sharded by space
(H3 parent cells): it answers *who might be nearby?* quickly, and may be slightly out of
date. The **assignment tier** is the source of truth, sharded by vehicle ID into Raft
groups: it answers *is this vehicle still free?* correctly, with conditional writes,
idempotency keys and fencing tokens. A gateway combines them. Phase 0 built the index tier
as a single process, and Phase 1 so far one Raft group of the assignment tier (three
`assignd` replicas); the rest is in the [outline](docs/outline.md).

```mermaid
flowchart LR
    LG["Open-loop load generator"] -->|UpdateLocations, FindNearest| IDX["indexd: in-memory H3 index"]
    IDX -->|/metrics: server-side times| LG
```

## Results

| Phase | Result | Where it ran |
|---|---|---|
| 0 | Nearest-k p99 1.47 ms, p99.9 1.82 ms at 2,000 queries/s, k = 10 (Phase 0's target: under 20 ms and 50 ms; revised to 10 ms and 25 ms through the gateway) | Local, one process |
| 0 | One process kept up with 1,280,000 updates/s (target: 10,000) | Local, one process |
| 1 | Leader killed under load: writable again within 1.88 s in all 10 runs (target: 2 s) | Local, three replicas |
| 1 | 500 assignments/s answered, but with an assign p99 of at least 1.55 s (target: 500/s with p99 under 500 ms, not met) | Local, three replicas |

More in [docs/results.md](docs/results.md).

## Limitations

- One machine, under WSL; the Phase 0 server and the generator share it on separate
  virtual CPUs (pinned with `taskset`, not dedicated cores), and talk over 127.0.0.1.
  There is no network and no sharding yet.
- The assignment tier is one Raft group of local processes, checked for linearizability,
  modelled in TLA+, and tested with a leader killed under load; what those checks do not
  prove is in the [fault report](docs/fault-report.md). Its median commit takes about 7 ms,
  but its tail grows with the rate (commit p99 247 ms at 500 assigns a second), likely from
  snapshots taken on the replica's loop (not tested).
- At light load, most of the measured latency is outside the server (its own p99 is
  0.13 ms); the likely cause, CPUs waking from idle, is not reproduced.

## Documents

- [Outline](docs/outline.md): goals, architecture, decisions, invariants and phases.
- [Results](docs/results.md): one section per phase, with how each number was measured.
- [Engineering notes](docs/notes/): the dated working notebook, one file per entry, named
  by date. Raw output stays outside the repository, in a local evidence folder with one
  subfolder per day; `evidence/<date>/<file>` in the notes means a file there, and each
  entry says how its runs were made and can be repeated.
- [Lessons learned](docs/lessons-learned.md): each problem or decision, in a fixed format.
- [Decisions](docs/decisions.md): each design decision and whether it held.
- [Fault report](docs/fault-report.md): the faults injected, the histories and models
  checked, the bugs found, and what they do not prove.
- [Benchmarks](bench/README.md): how to repeat the baseline and redraw the charts.
