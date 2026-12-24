## 2026-12-22: the load generator, changes after an automated review

An automated review of the load generator's pull request found 17 problems. The most
serious: when the server stalled, its slowest requests could disappear from the results.
These are fixed here:

- **Every measured request is now in the latency from the scheduled time:**
  - A failed request counts with the time it took to fail.
  - A request still unanswered when the run gives up on it, or never sent before the stop
    time, counts with the time it had waited by then. These are lower bounds, counted in
    the result as `censored`. Before, all of these were left out, and up to 1% of the
    schedule could go unsent with no trace in the percentiles: the requests that would have
    waited longest.
  - A test checks that the histogram holds exactly one value per measured request, with a
    server that never answers.
- **A run is valid only if** every stream sent at least 99% of its schedule, every
  measured request got an OK reply, and the server rejected no update as invalid. The
  result lists what failed in `invalid_because`. Before, a run with failed requests could
  still come out valid.
- **Updates the server drops** as not newer than the stored one are recorded, not counted
  against the run. The server checks the seq under the write lock, so a dropped update
  still takes the lock, and the write load on it is the same.
- **The end of a run:**
  - Each request has a 10 s deadline, and the generator waits 15 s for replies after the
    last send, so that normally every request ends by its own deadline first.
  - After that, what is left is cancelled, and the generator waits for all of it before
    reading any result. Before, results could be read while requests were still writing
    them (a data race).
  - Unanswered requests are counted for their own stream; before, every stream got one.
  - Waiting for a free in-flight slot now ends at the stop time. A test with a server that
    never answers found that, without it, the generator waited for a request's own deadline
    before it could stop (see the lessons).
- **Settings are checked before the run:**
  - rates must be numbers of zero or more;
  - the rush-hour peak must be at least the base rate;
  - a rush hour needs a positive rate, or none at all;
  - `-vehicles` must be at least `-batch`.

  Before, `-rush-hour -query-rate 0` (the "without queries" side of the lock rule) made the
  schedule loop until memory ran out. A peak factor below 1 made the random arrivals come
  at the peak rate throughout. The schedules now refuse invalid settings themselves, too.
- **Evenly spaced streams start at a random phase,** drawn from the seed. At 2,000 queries
  and 100 update batches per second, both starting at 0, every 20th query was due at the
  same moment as a batch, so how often they met was fixed rather than sampled. Random
  arrivals are unchanged, so earlier Poisson runs repeat exactly.
- **Counted for the measured window only:** waits for a free slot and lateness. The lock
  rule calls a setting inconclusive when updates are held back, and connecting to the server
  slows the first requests. The warm-up's slot waits are reported apart.
- **Per-second counts** of calls due, calls sent and OK replies, for the whole run, warm-up
  included. They are what the "schedule vs achieved rate" chart needs.
- **The server describes itself.** `indexd` now reports `geodispatch_server_info`. Its
  labels give:
  - the resolution, the fault injection, the mutex-profile rate and the shutdown drain;
  - GOMAXPROCS, the CPUs it may run on (read from the process), the commit and the Go
    version.

  The generator saves these in the result, with the server's counts of applied, rejected
  and dropped updates. It refuses a server that doesn't report them, or whose description
  changes during the run. Before, the server's settings were only in a free-text note.
- **`tools/loadtest.sh`:**
  - It works out its time limits from `-duration`, which must be given in whole seconds.
    Before, a fixed 2-minute limit could kill the server in the middle of a long run.
  - It fails if the server isn't running at the end, or doesn't stop cleanly.
  - It keeps the generator's own exit status.
  - It saves the server's output beside the result.
- **Smaller fixes:**
  - Latencies are rounded up to whole microseconds, not down.
  - Lateness is reported in fractions of a millisecond.
  - The result says that update rates are in calls of N updates.
  - The path-wide lint exclusion for seeded random numbers is replaced by a comment on each
    seeded source.
- **Tests that depended on timing:** the two lock-wait tests slept 10 ms and hoped the
  planted reader had the lock by then. The reader now reports when it has the lock, and the
  tests measure from that moment. If the test itself is too slow to issue its call in time,
  it skips, and CI fails on any skipped test, so it can't pass by accident.
- **New tests:**
  - a call in progress at SIGTERM finishes, and the server then stops cleanly (with the
    pause fault holding the call);
  - only the mutex profile is served on the metrics address, and only when asked for;
  - the server info is right;
  - the server's percentile is interpolated exactly within a bucket;
  - bucket bounds must match between the two reads;
  - the generator's settings check.

### Does the server's timer still see lock waits?

The server now times calls with a gRPC stats handler instead of an interceptor, so that
requests it can't decode are timed too. So I repeated the check from 2026-12-21 with the
same settings, from commit `eb7f6a5` with no uncommitted changes. Both runs were valid,
with no in-flight hits, and 6,000 update calls were measured in each.

| UpdateLocations | Server p99 | Server p99.9 | Generator p99 | Generator p99.9 |
|---|---|---|---|---|
| Without the holds | 0.17 ms | 0.37 ms | 1.6 ms | 2.3 ms |
| Holding the read lock 50 ms every 1 s | 43.1 ms | 51.0 ms | 44.0 ms | 51.6 ms |
| Predicted with the holds | 40 ms + 0.2 | 49 ms + 0.4 | | |

The server's p99 lies in the bucket from 36.2 to 43.1 ms, as on 2026-12-21. The new timer
sees lock waits too. The results are in my evidence folder (outside the repo,
`evidence\2026-12-22`, `loadgen-*-lockwait-*.json`), with the mutex profiles.

### Answered rather than changed

- **The fault-injection step in CI could run no test** if the tests were renamed. The test
  gate fails when no test passed. A proof renames them and the step fails.
- **Importing `net/http/pprof`** registers every profile on Go's default HTTP mux. `indexd`
  never serves that mux, and a test now checks that `/debug/pprof/heap` and the others
  answer 404.
- **Results in `bench/`:** the baseline's pull request saves the results its charts are
  drawn from.
- **Two batches for the same vehicle in flight at once** can arrive out of order. Then the
  server drops the older one, which the result now counts. Each vehicle comes round once
  per `vehicles ÷ batch` calls, a full second at the default rate, so it happens only when
  a call is held up that long.

