## 2026-12-21: random arrivals, and the server's own times

### Poisson arrivals

`loadgen -arrivals poisson` draws the request times from the seed; even spacing stays the
default. The tests check:

- the number of requests, within 4 standard deviations of rate × time, for five seeds;
- the gaps against the exponential distribution (Kolmogorov-Smirnov test), and that each gap
  is independent of the one before;
- the rate in each quarter of a rush hour;
- that the same seed gives the same schedule, and another seed a different one;
- that a generator that falls behind is marked invalid.

A test that can't fail shows nothing, so the gap test must also reject three wrong schedules:
even spacing, random gaps with the right mean but the wrong shape, and a rate that is 5% off.

A seed gives its own number of requests: 496.7 per second instead of 500 in the run below.
The 99% rule compares what was sent with what that seed scheduled.

### Server times precise enough to decide with

The histogram in `indexd` had buckets that double in width. A p99 read from it can be wrong
by up to a factor of 2, which is no use for a rule about a factor of 3. The buckets are now
19% apart. The result gives each percentile with the limits of its bucket.

The generator reads the histogram at the end of the warm-up and at the end of the run, and
reports only the calls in between.

### Check runs

20 seconds each, the first 5 left out, from commit `d251f02` with no uncommitted changes:
10,000 vehicles, 2,000 updates/s in batches of 100, 500 queries/s at k = 10, at most 16 in
flight per stream, `indexd` on CPUs 0–3 and the generator on 4–7. All three were valid. These
check the tools; they are not the baseline. FindNearest:

| Run | p99, scheduled time | p99, server | p99.9, scheduled time | p99.9, server |
|---|---|---|---|---|
| Even spacing | 1.6 ms | 0.15 ms | 2.6 ms | 0.36 ms |
| Poisson | 2.0 ms | 0.21 ms | 3.0 ms | 0.60 ms |
| Even, with a 200 ms pause every 5 s | 158 ms | 0.41 ms | 199 ms | 199 ms |

The last row shows what the server's times can't see. During a pause only the 16 requests in
flight wait inside the server. The others wait in the generator, so they never reach the
server's clock: its p99 says 0.41 ms while the p99 from the scheduled time is 158 ms. The
server's times are right for comparing time spent on the lock, but they are no measure of
what a client sees, and only hold if requests aren't being held back.

Update calls were too few here for a useful p99 (about 300 per run), which is why the lock
rule asks for 5,000 in each of its runs.

