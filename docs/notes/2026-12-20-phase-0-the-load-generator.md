## 2026-12-20: Phase 0, the load generator

### What it does

`cmd/loadgen` sends open-loop load to `indexd`: every request has a time fixed in advance,
and goes out then whatever the server does. Latency is measured from that scheduled time.
The time from the actual send is recorded too, only to show what it would hide.

- **Fleet:** N vehicles in GeoPulse's area (112.40 km²), each with a heading and a speed
  up to a top speed (flag), changing a little at each update. A vehicle reaching an edge
  turns back. Every update has the next sequence number and the real time it was made.
- **Hot spots:** a share of vehicles, and a share of query points, are placed around a few
  hot spots whose popularity falls with rank (Zipf); the rest are spread evenly. Count,
  exponent, shares and spread are flags. The seed fixes the fleet and the query points.
- **Rates:** updates per second (sent in batches of a fixed size, a flag) and queries per
  second, evenly spaced. An optional rush hour ramps both up to a peak and down again.
- **Validity:** a run counts only if each stream sent at least 99% of what it scheduled
  after the warm-up. The result says `"valid": false` otherwise, and the command exits 3.
  The number of requests in flight per stream is bounded; every time the bound is hit is
  counted, and the request waits, with the wait included in its latency.
- **Output:** one JSON file per run (the whole configuration, seed, git commit, Go version,
  CPUs, rates, p50/p90/p99/p99.9/max per call) and an HDR histogram log, written to the
  evidence folder outside the repository by default.
- [loadtest.sh](../../tools/loadtest.sh) starts a fresh `indexd` and the generator, each
  pinned to its own CPUs with `taskset`, stops both within 2 minutes, and writes the
  pinning into the result.

Evenly spaced arrivals were chosen over random ones, so that the generator adds no noise of
its own to the measured latency. Random arrivals can be added for the baseline if wanted.

### Proof that it sees a stalled server

`indexd` built with `-tags faultinject` can pause all request handling, here for 200 ms
every 5 seconds. A normal build doesn't contain this code; a test checks the symbol table of
both builds. Two 30-second runs, 5 s warm-up, 10,000 vehicles, 2,000 updates per second in
batches of 100, 500 queries per second with k = 10, at most 16 requests in flight per
stream, `indexd` on CPUs 0 to 3 and the generator on CPUs 4 to 7 of 16:

| Run | p99 from scheduled time | p99.9 from scheduled time | p99 from send time | p99.9 from send time | In-flight limit hits | Valid |
|---|---|---|---|---|---|---|
| No pause | 1.7 ms | 2.5 ms | 0.9 ms | 1.7 ms | 0 | yes |
| Pause 200 ms every 5 s | 155 ms | 198 ms | 3.5 ms | 198 ms | 511 | yes |

These are FindNearest numbers from runs on 2026-12-21, built from commit `7e447fd` with no
uncommitted changes. A first pair of runs, before the code was committed, gave 156 ms and
198 ms from the scheduled time.

**What to expect.** Requests are evenly spaced, so a pause of D = 200 ms every T = 5 s
catches D / T = 4% of them. One that is due u after the pause begins waits D - u. The share
of all requests that wait longer than x is therefore (D - x) / T, and the latency at
quantile q is the x for which that share is 1 - q:

    x = D - (1 - q) * T
    p99:    200 ms - 0.01  * 5,000 ms = 150 ms
    p99.9:  200 ms - 0.001 * 5,000 ms = 195 ms

The measured 155 ms and 198 ms are 5 ms and 3 ms above that. The formula leaves out the
normal latency, the generator's own lag (1.1 ms at p99 without the pause), and the time to
work off the queue after a pause, which likely explain the difference.

**The contrast with send time appears only when the in-flight limit is hit.** At 500
queries per second, the limit of 16 fills about 32 ms into a pause. The generator then
waits, and the later requests leave after the pause, so their own round trip looks fast.
Only the requests already in flight see the pause in full: 16 in each of 5 pauses, 80 of
12,500 or 0.64%. That is less than 1%, so the send-time p99 misses the pause, and more than
0.1%, so the send-time p99.9 still shows it. The update stream, at 20 batches per second,
never hit the limit, and both of its measures rose together, to 143 ms and 142 ms at p99.
With a limit too large to be hit, the queries would behave the same way.

### Proof that a starved generator is caught

The generator on one CPU, asked for 400,000 queries per second for 15 seconds, sent 4.89%
of its schedule (from the same commit, 2026-12-21). The run is marked invalid and the
command exits 3. Its numbers (a p99 lag of 11.4 s) are the generator's, not the server's.

The three results are saved outside the repo, in my evidence folder
(`%LOCALAPPDATA%\geodispatch\evidence\2026-12-21`), as `loadgen-*.json` and `.hlog`, and
the first, uncommitted runs in `evidence\2026-12-20` there. These are proof runs only. The
baseline comes in the next pull request.

