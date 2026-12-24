# Phase 1 measurements, decided before the runs (2026-12-24)

An AI tool chose these settings and rules, wrote the scripts and these notes, and ran
nothing yet with them; I have not reviewed them. They are written down before the runs,
as Phase 0's were, so that the results can't shape the rules.

The outline's Phase 1 asks to measure commit latency with and without batching,
assignments per second, and snapshot time. The target is 500 assignments per second.

## What runs

- One three-replica `assignd` group on my laptop, started fresh for each run, each
  replica on two CPUs of its own (0-1, 2-3, 4-5), and `cmd/assignload` on CPUs 6-9
  (`tools/assigntest.sh`). Each replica's log is on the Linux file system of WSL 2, an
  ext4 virtual disk on the laptop's NVMe SSD, and it syncs every write. Nothing else
  heavy runs during the measurements.
- The replicas run at the production settings: a 100 ms tick, an election timeout of 10
  ticks, a snapshot every 10,000 entries and 5,000 entries kept. Only `-batch` changes.
  That switch comes with the batching pull request (#29), not yet on main, so the runs
  wait for it; the scripts and these rules come first, so that they are fixed before
  any number is seen.
- assignload sends assigns at 250, 500, 1,000 and 2,000 per second, evenly spaced, to
  the leader, over 2,000 vehicles, with at most 256 in flight. Each assign answered OK
  is followed by its ride's complete, so each ride is two commands to the group.
- Each run is 70 s: a 10 s warm-up, then a 60 s window. Each setting (batching on or
  off, at each rate) runs three times, with seeds 1, 2 and 3, in rounds: run 1 of every
  setting, then run 2, then run 3 (`bench/phase1.sh`).

## What counts

A run counts only if (`bench/summarize_phase1.py`, tested in
`bench/test_summarize_phase1.py`):

- it is valid by assignload's own rules: the election check ran and found no election,
  and the server reported its Assign times, with the rest of its rules;
- both programs were built from one clean commit, without fault injection;
- the replica's server info gives the setting's batching mode and the production
  settings above, and the result's configuration is the setting's;
- the server reported commit times.

A setting is reported only if all three of its runs count. A run that does not count is
listed in the summary, not run again until it passes.

## What is reported

For each setting, the medians of its three runs:

- assignments per second: the assigns answered OK in the window, divided by its 60 s;
- assign latency from its scheduled send time, p50, p99 and p99.9, as the generator saw it;
- commit latency, p50 and p99, from the leader's own histogram: from the call's proposal
  to its result, so the wait to be taken, the commit by a quorum's log writes and syncs,
  and the apply;
- snapshots taken by the leader in the window, and their time, p50 and p99, from its
  histogram.

The target is met if, with batching on at 500 assigns per second, every one of the three
runs has at least 99% of them answered OK in the window (495 a second). Batching off is
compared at each rate, by the same figures; there is no pass or fail for the comparison.

The histograms' quantiles are bucket estimates: the summary gives the estimate, and the
result files keep each bucket's bounds.

## Not measured here

One machine, so no network between replicas: each message goes over 127.0.0.1. One
shard. The laptop's disk and WSL 2's virtual disk set the sync time, which the
[sync benchmark](2026-12-24-a-log-sync-benchmark.md) measured on the same machine.
