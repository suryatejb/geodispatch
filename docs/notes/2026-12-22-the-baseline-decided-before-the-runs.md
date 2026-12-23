## 2026-12-22: the baseline, decided before the runs

Written down and committed before the first baseline run.

### The settings

`bench/baseline.sh` runs every setting three times, in rounds: run 1 of every setting, then
run 2, then run 3, so that a slow drift of the machine spreads over all of them.

- **Every run:** 70 s, of which the first 10 s are a warm-up and the last 60 s are measured.
  It uses 10,000 vehicles, updates in batches of 100, seed 1, at most 256 calls in flight
  per stream, and evenly spaced arrivals. `indexd` runs on CPUs 0–3 and the generator on
  CPUs 4–7, of 16 on the machine. A run is 70 s, inside the 2-minute limit I set for runs.
- **Headline:** 10,000 updates/s and 2,000 queries/s at k = 10.
- **Profiling overhead and the lock rule:**
  - the headline, on 2 server CPUs (0–1), with the mutex profile and without it;
  - the same, without queries, with the profile;
  - the same three on the normal CPUs. There, the run without the profile runs once.
- **k:** 1, 5, 10 and 50, at the headline rates.
- **Queries alone:** 2,000 queries/s at k = 10, with no updates, same seed and length.
- **Random arrivals:** the headline with Poisson arrivals. Each of the three runs has its
  own seed: 1, 2 and 3.
- **Resolution:** 8 and 10, at the headline rates. 9, the default, is the k = 10 setting.
- **Update rate in steps:** 20,000, 40,000, 80,000 updates/s and so on, doubling, with the
  headline queries. The steps stop after the first one where two or three of its three runs
  are invalid. The generator's own lag shows whether the server or the generator stopped
  keeping up.

The mutex profile is on only in the runs of the lock rule, where both sides have it. The
headline numbers come from runs without it.

### Rules

- **Only valid runs count** towards a median. No run is retried: an invalid run is
  recorded, and every table says how many runs were valid. The script resumes where it
  stopped, skipping any run whose result is already saved from a commit with the same code.
- **Profiling overhead,** measured first: the median server p99 of updates and of queries,
  with and without the profile, over three runs each, on 2 server CPUs with queries. It is
  small if each differs by less than 10% or 0.1 ms, whichever is larger. The same is
  checked once on the normal CPUs. If it is not small, the lock rule still holds (both of
  its sides are profiled), but I say so beside its numbers.
- **The lock rule** is as written on 2026-12-21, on medians of three runs, with the
  server's times deciding. (Amended after the first runs: see "A change to how the lock
  rule is read" in "2026-12-22: the baseline, results".) It is inconclusive for a CPU
  setting if:
  - updates hit the in-flight limit there;
  - a run had fewer than 5,000 update calls;
  - or fewer than three runs were valid on a side.

  If it triggers, I measure how long the read and write locks are held, with a hold-time
  histogram, before changing anything. That histogram is checked first with the planted
  reader. Any lock change goes in its own pull request, with numbers before and after.
- **The results** are committed in `bench/results/phase0`, one file per run, and the
  charts in `bench/charts` are drawn from them by `bench/plot.py`. The HDR logs, the
  server's output and the mutex profiles stay in my evidence folder, outside the repo.

