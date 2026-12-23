## 2026-12-20: Phase 0, the server

### What `indexd` does

`cmd/indexd` serves the index over gRPC: batched `UpdateLocations` and `FindNearest`, with
the standard gRPC health check and Prometheus metrics on a separate HTTP address. Both
addresses default to 127.0.0.1. SIGINT or SIGTERM first marks the health check as not
serving, then lets calls in progress finish (up to 10 seconds), then stops. The health
check never touches the index, so a server busy with queries still answers it.

### Validation

Each update is checked on its own, so one bad update never rejects the rest of its batch.

| Rule | Reason | Why the limit |
|---|---|---|
| vehicle_id has 1 to 100 characters | `invalid_vehicle_id` | GeoPulse's limit |
| seq is present and at least 1 | `invalid_seq` | GeoPulse allows pings without one; they can't be ordered, so they're refused |
| latitude and longitude in range, not NaN or infinite | `invalid_position` | |
| speed 0 to 300 km/h | `invalid_speed` | GeoPulse's limit |
| event_time present and valid | `invalid_event_time` | |
| event_time at most 5 minutes ahead | `event_time_in_future` | device clocks drift by seconds; further ahead is a wrong clock, and would look fresh too long |

Duplicates and late arrivals are valid. They are dropped and counted (`duplicate`,
`out_of_order`), not reported as errors, because retries and replays produce them all the
time.

Whole requests are refused for: more than 1,000 updates in a batch (an ingester at 10,000
updates per second sending ten batches a second needs 1,000; a full batch is about 100 KB,
far below gRPC's 4 MB default), and k outside 1 to 100 (dispatch needs a few candidates;
the cap stops one query sorting the whole fleet while holding the index's lock).

The API changes are additive. `DropReason` and `dropped` are new, and the old
`REJECT_REASON_STALE_SEQ` is marked deprecated and never sent. The breaking check against
`phase0/02-index` passes (saved as `evidence/2026-12-20/b1-breaking-vs-02.txt`).

### Metrics

| Metric | What it counts |
|---|---|
| `geodispatch_updates_applied_total` | updates stored |
| `geodispatch_updates_rejected_total{reason}` | invalid updates |
| `geodispatch_updates_dropped_total{reason}` | duplicates and late arrivals |
| `geodispatch_requests_rejected_total{method, reason}` | whole requests refused |
| `geodispatch_rpc_duration_seconds{method, code}` | time per call (see the review changes below for its buckets) |
| `geodispatch_vehicles_indexed` | vehicles the index knows |

Every reason starts at zero, so a dashboard shows a flat line rather than a gap.

### Tests

The server runs in memory (gRPC over `bufconn`, no network port). For each bad input, the
test checks the reason in the response, and that the counter for that reason went up by
exactly one while no other counter changed. A smoke test builds the real binary, runs it on
127.0.0.1 with system-chosen ports, sends updates and a query, reads `/metrics`, and stops
it with SIGTERM.

**Planted bug:** with the future-time check switched off in a throwaway copy, the test for
that reason fails (`got applied:1, want one rejection for
REJECT_REASON_EVENT_TIME_IN_FUTURE`). Saved as
`evidence/2026-12-20/b3-planted-future-check.txt`.

All checks passed locally: 110 tests with the race detector, none skipped, and 30 seconds
of fuzzing.

### The race-detector test is slow on CI-sized machines

After it was restored to 200 vehicles × 60 updates, the concurrent update and query test
made PR 2's test job take 10 min 18 s, close to its 15-minute limit. On my machine (16
threads) the test takes about 10 s with the race detector. Limited to 2 cores, it didn't
finish within a 3-minute cap; without the race detector it took 3.6 s on 2 cores. So the
race detector's overhead, with four readers that never pause, makes the difference on small
machines. A likely contributor, not yet measured: a search holds the read lock for its
whole run. I haven't changed the test, its size or the time limit.

