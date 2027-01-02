# Phase 1 measurements: summary

Written by bench/summarize_phase1.py from the result files beside it. Medians of three runs. Assign latency is the generator's, over the 60 s window; commit and snapshot times are the leader's own histograms (bucket estimates), from the end of the warm-up until the generator's last read, after its drain. "≥" marks a lower bound: an assign quantile of a run with censored assigns (recorded with the time they had waited when the run gave up on them) or one that reads the generator's histogram top (60 s), and a commit or snapshot quantile past the histogram's last bucket.

Snapshots taken per run of a reported setting: 3 to 8. With few snapshots in a run, its snapshot p99 is in effect the slowest one's bucket.

Commit: 3ff457626caf43b192ac483d6110442a499ff0b6

Evidence folder: the default one (from WSL, the Windows user's local application data).

Go: go version go1.26.12 linux/amd64;  local  1 v1 off linux amd64

Limits: One machine (its kernel, CPU and memory are under "Where they ran"), one shard: the three replicas and the generator share its CPUs (pinned apart, but to virtual CPUs, which may share physical cores), all three replicas' logs sync to one shared disk, and every message goes over loopback, so there is no network delay. Separate machines would give other numbers.

Where they ran: three assignd replicas on CPUs 0-1 2-3 4-5, assignload on CPUs 6-9 (taskset); replica data directories on ext4 (findmnt); kernel 6.6.87.2-microsoft-standard-WSL2, 13th Gen Intel(R) Core(TM) i7-13620H, 16 CPUs, 6.8 GiB of memory

Latency limit (provisional; the outline sets none): in every run, the generator's assign p99 under 500 ms. The throughput figure and the target keep to it. The table gives every setting that counted, under the limit or not (a p99 that is only a lower bound counts as under it only if the run gives an upper bound under it: its p99.9, when at most 0.9% of its measured assigns are censored); the problems below give the latency of each run that did not count and has a readable result, marked as not counted (and, if the runs come from more than one commit or machine set-up, with the one it was measured on), and the list after them the latency of each counted run of a setting not reported (or, if the runs come from more than one commit or machine set-up, why it does not list them): together they are the whole latency-versus-rate curve.

| Setting | OK assigns/s | assign p50 / p99 / p99.9 (ms) | every run's assign p99 under 500 ms | commit p50 / p99 (ms) | snapshots, p50 / p99 (ms) |
|---|---|---|---|---|---|
| batch-on-250 | 250.0 | 7.21 / 44.00 / 269.82 | yes | 6.66 / 19.68 | 3, 188.5 / 342.8 |
| batch-on-500 | 500.0 | ≥ 8.08 / ≥ 372.48 / ≥ 580.10 | no | 7.53 / 247.40 | 6, 409.6 / 682.3 |
| batch-on-1000 | 1000.0 | 8.72 / 1361.92 / 1763.33 | no | 8.14 / 1171.70 | 8, 615.8 / 1923.6 |
| batch-on-2000 | 2000.0 | ≥ 14.18 / ≥ 1136.64 / ≥ 1312.77 | no | 11.74 / 1088.65 | 6, 579.3 / 1364.6 |
| batch-off-250 | not reported: a run did not count | | | | |
| batch-off-500 | not reported: a run did not count | | | | |
| batch-off-1000 | not reported: a run did not count | | | | |
| batch-off-2000 | not reported: a run did not count | | | | |

Highest rate at which every run counts and has its assign p99 under 500 ms, batching on: 250 assigns/s; at 500, a run's assign p99 was not under 500 ms

Highest rate at which every run counts and has its assign p99 under 500 ms, batching off: none of the rates; at 250, a run did not count

Target (500 assigns/s, batching on, every run at least 99% of it answered OK and its assign p99 under 500 ms): not met: run 1's assign p99 was not under 500 ms; run 3's assign p99 was only a lower bound, with no upper bound under 500 ms

Problems (runs that did not count, and why settings are not reported):

- batch-off-250 run 1: the run is invalid: ['Assign: 2007 measured requests failed map[FailedPrecondition:2007]', 'rides: 2007 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7261 times', 'rides: 739 of 8000 vehicles free at the end']; 216.6 assigns/s answered OK in the window, not counted; assign p50 / p99 2003.97 / 2201.60 ms, not counted (2007 answered with an error)
- batch-off-250 run 2: the run is invalid: ['Assign: 1417 measured requests failed map[FailedPrecondition:1417]', 'rides: 1417 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7100 times', 'rides: 900 of 8000 vehicles free at the end']; 226.4 assigns/s answered OK in the window, not counted; assign p50 / p99 2000.89 / 2369.53 ms, not counted (1417 answered with an error)
- batch-off-250 run 3: the run is invalid: ['Assign: 2020 measured requests failed map[FailedPrecondition:2020]', 'rides: 2020 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7204 times', 'rides: 796 of 8000 vehicles free at the end']; 216.3 assigns/s answered OK in the window, not counted; assign p50 / p99 2000.89 / 2024.45 ms, not counted (2020 answered with an error)
- batch-off-500 run 1: the run is invalid: ['Assign: 18906 measured requests failed map[FailedPrecondition:18906]', 'rides: 18906 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7418 times', 'rides: 582 of 8000 vehicles free at the end']; 184.9 assigns/s answered OK in the window, not counted; assign p50 / p99 0.79 / 3637.25 ms, not counted (18906 answered with an error)
- batch-off-500 run 2: the run is invalid: ['Assign: 18611 measured requests failed map[FailedPrecondition:18611]', 'rides: 18611 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7377 times', 'rides: 623 of 8000 vehicles free at the end']; 189.8 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.81 / ≥ 3588.09 ms, not counted (1 censored, 18611 answered with an error, so these are lower bounds)
- batch-off-500 run 3: the run is invalid: ['Assign: 17174 measured requests failed map[FailedPrecondition:17174]', 'rides: 17174 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7286 times', 'rides: 714 of 8000 vehicles free at the end']; 213.8 assigns/s answered OK in the window, not counted; assign p50 / p99 0.89 / 5267.45 ms, not counted (17174 answered with an error)
- batch-off-1000 run 1: the run is invalid: ['Assign: 51888 measured requests failed map[FailedPrecondition:51888]', 'rides: 53545 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7328 times', 'rides: 672 of 8000 vehicles free at the end']; 135.2 assigns/s answered OK in the window, not counted; assign p50 / p99 0.51 / 2342.91 ms, not counted (51888 answered with an error)
- batch-off-1000 run 2: the run is invalid: ['Assign: 51891 measured requests failed map[FailedPrecondition:51891]', 'rides: 53577 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7361 times', 'rides: 639 of 8000 vehicles free at the end']; 135.2 assigns/s answered OK in the window, not counted; assign p50 / p99 0.50 / 2031.62 ms, not counted (51891 answered with an error)
- batch-off-1000 run 3: the run is invalid: ['Assign: 51014 measured requests failed map[FailedPrecondition:51014]', 'rides: 52681 assigns found no free vehicle; use more vehicles', 'rides: assign failed with DeadlineExceeded 2143 times', 'rides: complete failed with DeadlineExceeded 4934 times', 'rides: 923 of 8000 vehicles free at the end']; 149.8 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.59 / ≥ 3272.70 ms, not counted (1 censored, 51014 answered with an error, so these are lower bounds)
- batch-off-2000 run 1: the run is invalid: ['Assign: 111143 measured requests failed map[FailedPrecondition:111143]', 'rides: 122978 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7363 times', 'rides: 637 of 8000 vehicles free at the end']; 147.6 assigns/s answered OK in the window, not counted; assign p50 / p99 0.51 / 1995.78 ms, not counted (111143 answered with an error)
- batch-off-2000 run 2: the run is invalid: ['Assign: 110145 measured requests failed map[FailedPrecondition:110145]', 'rides: 121977 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7342 times', 'rides: 658 of 8000 vehicles free at the end']; 164.2 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.50 / ≥ 1678.34 ms, not counted (1 censored, 110145 answered with an error, so these are lower bounds)
- batch-off-2000 run 3: the run is invalid: ['Assign: 110818 measured requests failed map[FailedPrecondition:110818]', 'rides: 122656 assigns found no free vehicle; use more vehicles', 'rides: complete failed with DeadlineExceeded 7501 times', 'rides: 499 of 8000 vehicles free at the end']; 153.0 assigns/s answered OK in the window, not counted; assign p50 / p99 ≥ 0.52 / ≥ 1775.62 ms, not counted (1 censored, 110818 answered with an error, so these are lower bounds)
