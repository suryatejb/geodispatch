# Phase 1 measurements: summary

Written by bench/summarize_phase1.py from the result files beside it. Medians of three runs. Assign latency is the generator's, over the 60 s window; commit and snapshot times are the leader's own histograms (bucket estimates), from the end of the warm-up until the generator's last read, after its drain. "≥" marks a lower bound: an assign quantile of a run with censored assigns (recorded with the time they had waited when the run gave up on them) or one that reads the generator's histogram top (60 s), and a commit or snapshot quantile past the histogram's last bucket.

Snapshots taken per run of a reported setting: 3 to 8. With few snapshots in a run, its snapshot p99 is in effect the slowest one's bucket.

Commit: 51ca73f7d65e2877f020bcd4b2b6eec691d03c26

Evidence folder: the default one (from WSL, the Windows user's local application data).

Go: go version go1.26.12 linux/amd64;  local  1 v1 off linux amd64

Limits: One machine (its kernel, CPU and memory are under "Where they ran"), one shard: the three replicas and the generator share its CPUs (pinned apart, but to virtual CPUs, which may share physical cores), all three replicas' logs sync to one shared disk, and every message goes over loopback, so there is no network delay. Separate machines would give other numbers.

Where they ran: three assignd replicas on CPUs 0-1 2-3 4-5, assignload on CPUs 6-9 (taskset); replica data directories on ext4 (findmnt); kernel 6.6.87.2-microsoft-standard-WSL2, 13th Gen Intel(R) Core(TM) i7-13620H, 16 CPUs, 6.8 GiB of memory

Latency limit (provisional; the outline sets none): in every run, the generator's assign p99 under 500 ms. The throughput figure and the target keep to it. The table gives every setting that counted, under the limit or not (a p99 that is only a lower bound counts as under it only if the run gives an upper bound under it: its p99.9, when at most 0.9% of its measured assigns are censored); the problems below give the latency of each run that did not count and has a readable result, marked as not counted (and, if the runs come from more than one commit or machine set-up, with the one it was measured on), and the list after them the latency of each counted run of a setting not reported (or, if the runs come from more than one commit or machine set-up, why it does not list them): together they are the whole latency-versus-rate curve.

| Setting | OK assigns/s | assign p50 / p99 / p99.9 (ms) | every run's assign p99 under 500 ms | commit p50 / p99 (ms) | snapshots, p50 / p99 (ms) |
|---|---|---|---|---|---|
| batch-on-250 | 250.0 | ≥ 729.09 / ≥ 979.46 / ≥ 1005.57 | no | 754.30 / 977.50 | 3, 188.5 / 288.2 |
| batch-on-500 | 500.0 | ≥ 954.37 / ≥ 1546.24 / ≥ 1607.68 | no | 943.93 / 1554.47 | 6, 289.6 / 484.8 |
| batch-on-1000 | 1000.0 | ≥ 1146.88 / ≥ 1800.19 / ≥ 1864.70 | no | 1125.66 / 1907.86 | 8, 409.6 / 577.4 |
| batch-on-2000 | not reported: a run did not count | | | | |
| batch-off-250 | 250.0 | ≥ 887.29 / ≥ 1321.98 / ≥ 1340.41 | no | 907.27 / 1252.60 | 3, 188.5 / 288.2 |
| batch-off-500 | not reported: a run did not count | | | | |
| batch-off-1000 | not reported: a run did not count | | | | |
| batch-off-2000 | not reported: a run did not count | | | | |

Highest rate at which every run counts and has its assign p99 under 500 ms, batching on: none of the rates; at 250, a run's assign p99 was not under 500 ms

Highest rate at which every run counts and has its assign p99 under 500 ms, batching off: none of the rates; at 250, a run's assign p99 was not under 500 ms

Target (500 assigns/s, batching on, every run at least 99% of it answered OK and its assign p99 under 500 ms): not met: run 1's assign p99 was not under 500 ms; run 2's assign p99 was not under 500 ms; run 3's assign p99 was not under 500 ms

Problems (runs that did not count, and why settings are not reported):

- batch-on-2000 run 1: the run is invalid: ['Assign: 8727 measured requests failed map[FailedPrecondition:8727]', 'rides: 8727 assigns found no free vehicle; use more vehicles']; 1854.5 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 1526.78 / ≥ 2328.57 ms, not counted (2 censored, 8727 answered with an error, so these are lower bounds)
- batch-on-2000 run 2: the run is invalid: ['Assign: 8714 measured requests failed map[FailedPrecondition:8714]', 'rides: 8714 assigns found no free vehicle; use more vehicles']; 1854.8 assigns/s answered OK in the window, not counted; assign p50 / p99 1521.66 / 2289.66 ms, not counted (8714 answered with an error)
- batch-on-2000 run 3: the run is invalid: ['Assign: 2698 measured requests failed map[FailedPrecondition:2698]', 'rides: 2698 assigns found no free vehicle; use more vehicles']; 1955.0 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 1502.21 / ≥ 2177.02 ms, not counted (2 censored, 2698 answered with an error, so these are lower bounds)
- batch-off-500 run 1: the run is invalid: ['Assign: 19263 measured requests failed map[FailedPrecondition:19263]', 'rides: 19263 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7946 times', 'rides: 54 of 8000 vehicles free at the end']; 178.9 assigns/s answered OK in the window, not counted; assign p50 / p99 0.78 / 3293.18 ms, not counted (19263 answered with an error)
- batch-off-500 run 2: the run is invalid: ['Assign: 25874 measured requests failed map[FailedPrecondition:25874]', 'rides: 25874 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 8000 times', 'rides: 0 of 8000 vehicles free at the end']; 68.8 assigns/s answered OK in the window, not counted; assign p50 / p99 0.71 / 3266.56 ms, not counted (25874 answered with an error)
- batch-off-500 run 3: the run is invalid: ['Assign: 19102 measured requests failed map[FailedPrecondition:19102]', 'rides: 19102 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7985 times', 'rides: 15 of 8000 vehicles free at the end']; 181.6 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.79 / ≥ 3364.86 ms, not counted (1 censored, 19102 answered with an error, so these are lower bounds)
- batch-off-1000 run 1: the run is invalid: ['Assign: 60000 measured requests failed map[FailedPrecondition:60000]', 'rides: 61841 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 8000 times', 'rides: 0 of 8000 vehicles free at the end']; 0.0 assigns/s answered OK in the window, not counted; assign p50 / p99 0.53 / 1.28 ms, not counted (60000 answered with an error)
- batch-off-1000 run 2: the run is invalid: ['Assign: 59999 measured requests failed map[FailedPrecondition:59999]', 'rides: 61837 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 8000 times', 'rides: 0 of 8000 vehicles free at the end']; 0.0 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.56 / ≥ 1.41 ms, not counted (1 censored, 59999 answered with an error, so these are lower bounds)
- batch-off-1000 run 3: the run is invalid: ['Assign: 60000 measured requests failed map[FailedPrecondition:60000]', 'rides: 61837 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 8000 times', 'rides: 0 of 8000 vehicles free at the end']; 0.0 assigns/s answered OK in the window, not counted; assign p50 / p99 0.54 / 1.30 ms, not counted (60000 answered with an error)
- batch-off-2000 run 1: the run is invalid: ['Assign: 119999 measured requests failed map[FailedPrecondition:119999]', 'rides: 131951 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 8000 times', 'rides: 0 of 8000 vehicles free at the end']; 0.0 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.55 / ≥ 1.33 ms, not counted (1 censored, 119999 answered with an error, so these are lower bounds)
- batch-off-2000 run 2: the run is invalid: ['Assign: 119999 measured requests failed map[FailedPrecondition:119999]', 'rides: 131931 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 8000 times', 'rides: 0 of 8000 vehicles free at the end']; 0.0 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.56 / ≥ 1.38 ms, not counted (1 censored, 119999 answered with an error, so these are lower bounds)
- batch-off-2000 run 3: the run is invalid: ['Assign: 119999 measured requests failed map[FailedPrecondition:119999]', 'rides: 131933 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 8000 times', 'rides: 0 of 8000 vehicles free at the end']; 0.0 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.56 / ≥ 1.37 ms, not counted (1 censored, 119999 answered with an error, so these are lower bounds)
