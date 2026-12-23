## 2026-12-21: decided before the baseline

Written down before any baseline run, so the results can't influence the rules.

### What would justify changing the index lock

The index has one read-write lock, and on 2 cores a test showed writers waiting behind
readers. I measure first, and change the lock only if the baseline shows one of these:

1. **Updates don't keep up:** with queries running, less than 99% of the scheduled updates
   are sent, although the same update rate without queries reaches 99%.
2. **Updates get much slower:** the p99 update latency with queries running is more than 3
   times the p99 without them, at the same update rate, **and** more than 5 ms. Both must
   hold. Each side is the median of three runs.

The 5 ms minimum is there because 3 times a very small number is still a small number. The
outline sets no target for update latency, so I chose 5 ms.

If neither happens, the single lock stays, and the numbers are recorded as the reason.

How it is measured:

- **With and without queries, on two settings:** `indexd` on its normal CPUs, and limited to
  2 CPUs, where the problem showed up. The result records which setting triggers the rule,
  if either does.
- **The server's own call times decide the second condition**
  (`geodispatch_rpc_duration_seconds`). The generator's numbers are reported beside them.
  They contain the generator's own lag, about 1 ms at p99, on both sides, which makes the
  ratio look smaller than it is.
- **The server's timer must see lock waits:** shown before the baseline, with a planted
  reader that holds the lock (see "Does the server's timer see lock waits?" below).
- **Enough calls:** at least 5,000 update calls in the measured part of every run of this
  rule (not of the other baseline settings), so that 50
  of them lie above the p99. Updates go in batches, so the measured time must be at least
  5,000 × batch size ÷ update rate: 50 s for 10,000 updates/s in batches of 100. If the batch
  size changes, the runs get longer. Every run stops after 2 minutes; if a setting would need
  more than that, I ask first.
- **Mutex profile in every run of the rule:** `indexd -mutex-profile-rate 1`, with and without
  queries alike, so both sides are measured the same way, and the profile is saved as evidence.
- **No held-back updates:** if the update stream hits its in-flight limit, the server's times
  are too low (see below). The rule is then **inconclusive** for that setting, not passed, and
  the mutex profile is what I look at instead.
- **The cause is checked:** two CPUs shared with queries slow updates down even without a
  lock. If the rule triggers, I look at the mutex profile before changing anything, to see
  whether the time really goes into waiting for the index lock.

### Arrival timing

The baseline uses evenly spaced requests. In addition, three runs at k = 10 use random
arrivals (Poisson, each with its own fixed seed), because real requests come in bursts and
even spacing never does. The 99% validity rule applies to them too.

