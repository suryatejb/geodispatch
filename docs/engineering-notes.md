# Engineering notes

My dated working notebook: measurements, experiments, dead ends, and how each number was
produced. Output is copied from saved runs and shortened only where it says so.

Raw output stays outside the repository, in a local evidence folder, one subfolder per
day: `evidence/<date>/<file>` below means that folder. It is not published, so every entry
also says how the run was made and can be repeated.

## 2026-12-20: Phase 0, foundations

### Environment

| Item | Value |
|---|---|
| Build and test | WSL2, Ubuntu 24.04, with the repository on the Windows drive (`/mnt/c`) |
| Go | 1.26.12, pinned in `go.mod` (1.26.0 at first; see below) |
| C compiler (needed by the race detector) | gcc 13.3.0 |
| Tools | pinned with checksums in [install-tools.sh](../tools/install-tools.sh) |

I build in WSL rather than on Windows because it is Linux, like CI and the later Kubernetes
nodes, and because Windows has no C compiler here. I expected H3 to need one too, since the
outline lists `h3-go` as a cgo binding. From v4.6.0 it is written in pure Go, so only the
race detector needs a compiler.

`go.mod` has a `go` line and no `toolchain` line. I wanted both, but `go mod tidy` removes a
`toolchain` line that names the same version as the `go` line.

### Which breaking-change rules, and why

`buf` offers four sets of rules, from strict to loose: `FILE`, `PACKAGE`, `WIRE_JSON` and
`WIRE`. I use `WIRE_JSON`, plus two single rules.

- **What has to hold:** during a rolling upgrade (Phase 7), old and new binaries exchange
  messages. `WIRE_JSON` fails any change that would stop them understanding each other.
- **Why not the stricter `FILE`:** it also protects generated source code used by other
  repositories. Mine is used only here, where the compiler already finds such breaks. `FILE`
  would also forbid ever removing a field, even safely.
- **Why two rules more:** `WIRE_JSON` looks only at messages. Removing a method or a service
  breaks an old client just as badly, so `RPC_NO_DELETE` and `PACKAGE_SERVICE_NO_DELETE`
  are added by name.

### Proof that the check can fail

`speed_kmh` was deleted from `LocationUpdate` in the working tree and compared with `HEAD`,
which was then commit `3039559`. The edit was then reverted.

```text
$ git diff --stat
 api/geodispatch/v1/location.proto | 1 -
 1 file changed, 1 deletion(-)
$ buf breaking --against .git#ref=HEAD
api/geodispatch/v1/location.proto:29:1:Previously present field "5" with name "speed_kmh" on message "LocationUpdate" was deleted without reserving the name "speed_kmh".
api/geodispatch/v1/location.proto:29:1:Previously present field "5" with name "speed_kmh" on message "LocationUpdate" was deleted without reserving the number "5".
exit status 100
```

This was repeated on the same day after the move to Go 1.26.12, with the same result. The raw
output of that run, including the edit and the clean check after reverting it, is saved
outside the repository as `evidence/2026-12-20/a3-breaking.txt`.

The same deletion with the number and the name reserved is allowed, as intended. The run
above didn't save this case; it was repeated on 2026-12-22 and saved as
`evidence/2026-12-22/proofs-pr1b/breaking-reserved-allowed.txt`:

```text
$ bash tools/check-breaking.sh HEAD   # speed_kmh removed, number and name reserved
self-test: buf reports a deleted field
no breaking changes against HEAD
exit status 0
```

### The rules themselves can't be weakened unnoticed

`buf breaking` takes its rules from the `buf.yaml` of the code being checked. A change
could therefore add an exception to the rules and break the API in the same commit, and the
check would pass. So when `buf.yaml` differs from the base, the check runs a second time
with the base's rules. Proof: with an `ignore` for `query.proto` added to `buf.yaml` and a
field deleted from it, `buf breaking` alone accepts the change, and the check fails on the
second run (`evidence/2026-12-22/proofs-pr1c/breaking-weakened-rules.txt`). Two earlier
attempts proved nothing and are kept beside it: one had the wrong path in `ignore`, and one
ignored `location.proto`, which also switched off the self-test.

### A check with nothing to compare must not look like a pass

When the API is first added, `main` has no earlier version to compare with.
[check-breaking.sh](../tools/check-breaking.sh) handles that openly:

1. Every run first deletes a field from a copy of the API and requires `buf` to report it.
2. If the base has an API, the real comparison runs.
3. If the base has none, that is accepted only if none ever existed in its history, and CI
   shows a warning. If there used to be one, the check fails.

### Known vulnerabilities

With Go 1.26.0, `govulncheck` reported 25 vulnerabilities that the code can reach, all in
Go's own standard library and all fixed by Go 1.26.12. They were accepted by ID in
`.vulnaccept` for a short time, and then I moved to Go 1.26.12 and removed the entries.
That first run's output wasn't saved. It was repeated on 2026-12-22 in a throwaway copy of
this pull request with the `go` line set back to 1.26.0
(`evidence/2026-12-22/proofs-pr1b/vuln-go1.26.0.txt`).

With the standard library clean, one more showed up: GO-2026-7052 in `golang.org/x/net`
v0.60.0, which gRPC pulls in (saved as `evidence/2026-12-20/a1-vuln.txt`). Version 0.64.0 fixes it. After both upgrades `govulncheck`
finds nothing reachable, and `.vulnaccept` lists nothing.

`tools/vulngate` fails CI on any reachable vulnerability not listed in `.vulnaccept`. A
listed one stops being accepted on its expiry date, and a date more than 90 days ahead is
refused, so no acceptance is permanent. A listed ID that no longer appears is reported, so
the list doesn't fill up with old entries.

### Nothing needs cgo

`h3-go` used to need cgo, and a dependency like that would make cross-compiling and static
builds harder. The outline still assumes it does (section 6); I've left its wording as it
is. (On 2026-12-22 I had that line corrected: see "2026-12-22: my answers to the open
questions".) The index pull request adds `h3-go` v4.6.0, and the check then passing with it is the
evidence that it has no cgo files. [check-nocgo.sh](../tools/check-nocgo.sh) fails CI if one comes back. A
build with `CGO_ENABLED=0` alone is not enough: a package can carry a cgo version and a
pure Go version of the same code, and the build then quietly picks the pure Go one. So the
script first lists every dependency outside the standard library that has cgo files, and
fails if there is one. Then it builds and vets everything without cgo.

Proof that it can fail: with a file importing `"C"` planted in a throwaway copy, it reports
the package and exits 1 (saved as `evidence/2026-12-20/a1-nocgo-planted.txt`). A first
attempt planted the file in a package that doesn't exist on this branch; the check passed,
correctly, and that attempt proves nothing.

### How CI gets Go

Every CI job installs Go through one shared step (`.github/actions/go`, which runs
`tools/install-go.sh`). It reads the version from the `go` line of `go.mod`, downloads that
archive from go.dev, and installs it only if its SHA-256 matches the one in
`tools/go.sha256`, copied from Go's official release list. `GOTOOLCHAIN=local` stops Go
from downloading a different toolchain on its own.

With one digit group of the checksum changed, the step fails and installs nothing (saved
as `evidence/2026-12-20/c1-go-checksum.txt`):

```text
/tmp/tmp.P883zBak6x/go1.26.12.linux-amd64.tar.gz: FAILED
sha256sum: WARNING: 1 computed checksum did NOT match
checksum mismatch for go1.26.12.linux-amd64.tar.gz: not installing it
exit status 1
```

`actions/setup-go` also cached Go's downloaded modules and build output between runs. The
shared step doesn't, so jobs may take a little longer.

## 2026-12-20: Phase 0, the spatial index

### How the index is built

`internal/index` keeps, for each vehicle, its newest position, sequence number, event time
and H3 cell, and for each occupied cell the set of available vehicles in it. The resolution
is 8, 9 or 10. An update counts only if its sequence number is higher than the stored one.
One read-write lock guards everything. Vehicles that report themselves unavailable are
remembered, so that an old update can't bring them back, but they are in no cell.

### When a nearest-k search may stop

The search looks at the cell containing the query point, then at the ring of cells around
it, then at the next ring. Stopping as soon as k vehicles are found gives wrong answers: the
point can be near the edge of its cell, with a closer vehicle just across it. The search may
stop only when no unsearched cell can hold a closer vehicle.

**The bound.** Call the next ring n, and let R be a distance that no point of any cell
exceeds, measured from that cell's center.

1. Neighboring cells are at most one ring apart, so the shortest path from the query point
   to anything outside the searched rings enters some cell c of ring n, at a point x.
2. That path is at least as long as the distance to x. By the triangle inequality, this is
   at least the distance to the center of c, minus R.
3. So nothing unsearched is closer than the smallest (distance to center) - R in ring n.
   When the k-th best vehicle is closer than that, the search stops.

**R.** H3 draws its hexagons on the flat faces of an icosahedron. There, the centers of
neighboring cells are 0.38196601125 / √7^resolution apart (in Earth radii; the constant is
in the H3 source), and a hexagon's corner is that spacing / √3 from its center. Projecting a
face onto the sphere only shortens distances, so this flat value is an upper limit
everywhere. A cell that crosses an edge of the icosahedron is covered too: the projections
of two neighboring faces agree along their shared edge, so the limit holds for each part of
the path.

**Checked against H3 itself.** The longest center-to-corner distance in 20,384 cells per
resolution (random cells worldwide, the 12 pentagons, and the cells around them):

| Resolution | Longest seen | Derived limit | R used, with the margin |
|---|---|---|---|
| 8 | 585.157 m | 585.167 m | 591.0 m |
| 9 | 221.170 m | 221.172 m | 223.4 m |
| 10 | 83.594 m | 83.595 m | 84.4 m |

**The margin** is 1% of R, so at least 0.8 m. It covers floating-point rounding, which is
far smaller. It can cost an extra ring now and then, but never a wrong answer.

**Full scan.** Once the rings would cover more cells than are occupied, the search looks at
every occupied cell instead. Without this, a query far from the fleet, or one asking for
more vehicles than exist, would walk through millions of empty cells.

### Proof that the tests can fail

Each bug was planted in a throwaway copy of the code, and the same tests were run on it.

| Planted bug | Result |
|---|---|
| Stop as soon as k vehicles are found | 15 subtests fail |
| R at half its value | 14 subtests fail |
| Accept an update with an equal sequence number | 3 subtests fail |

The early stop, as planted:

```diff
-		if s.ruledOut(nearest) {
+		if len(s.best) == s.k { // PLANTED BUG: stop as soon as k are found
```

One of its failures, shortened to the first lines. The wrong answer is 198 m further away:

```text
    --- FAIL: TestNearestMatchesBruteForce/resolution_9/New_York (10.96s)
        nearest_test.go:25: [rapid] failed after 0 tests: Nearest(40.8, -73.89999999999999, 1) at resolution 9, result 1 of 1:
              index       vehicle-781849 at 1337.339 m
              brute force vehicle-690987 at 1139.694 m
```

The early stop was caught in New York, around a pentagon, at the date line and at the north
pole, at all three resolutions. It was not caught by the fleets spread over the whole world.
Those are so sparse that the full scan answers them, so they test that path and not the stop
rule.

### Vehicles per cell

GeoPulse's simulator places vehicles evenly between latitude 40.700 and 40.800 and between
longitude -74.020 and -73.900. That is 112.40 km². For 10,000 vehicles, from
`go run ./tools/celldensity`:

| Resolution | Mean cell area there | Cells covering the area | Vehicles per cell |
|---|---|---|---|
| 8 | 0.74121 km² | 151.6 | 65.94 |
| 9 | 0.10589 km² | 1,061.5 | 9.42 |
| 10 | 0.01513 km² | 7,430.7 | 1.35 |

These are averages for an evenly spread fleet. Real demand has hot spots, where a cell holds
many more. They don't decide the resolution: the latency measurements later in this phase
do.

### Test run

All checks passed locally before the commit: 82 tests with the race detector, none skipped,
and 30 seconds of fuzzing (728,176 inputs) without a failure. That run's output wasn't
saved; the same checks at this pull request's final commit are. Agreeing with a brute-force
search on every input the tests draw is strong evidence that the answers are right, not a
proof. It says nothing yet about speed, which hasn't been measured.

**A test that was cut, then restored.** The test that runs updates and queries at the same
time was written for 200 vehicles × 60 updates. To make one local run faster, it was cut to
100 × 30, a quarter of the updates, and committed that way. That was a compromise: fewer
interleavings give the race detector less chance to see a rare bug. It is back at 200 × 60.
Run three times with the race detector (`go test -race -count=3`), each run passed in about
10 seconds, with a peak memory use of 118 MiB (saved as
`evidence/2026-12-20/a6-concurrent-race-x3.txt`).

**Why it is fast on one machine and very slow on another.** The test was investigated in a
throwaway copy with counters added; the test itself was not changed. Both runs used the race
detector and only this test, so `-p` and other tests running at the same time made no
difference. The difference is the number of cores: 16 (`GOMAXPROCS=16`) against 2
(`taskset -c 0,1`, `GOMAXPROCS=2`).

| Cores | Writes per second | Reads per second | Mean write call | Mean read | Result |
|---|---|---|---|---|---|
| 16 | about 4,500 | about 18,000 | 0.9 ms | 0.22 ms | passed in 10.2 s |
| 2 | 130 to 220 | 11,000 to 25,000 | 18 to 26 ms | 0.16 to 0.25 ms | 45,710 of 48,000 writes after the 5-minute cap |

On 2 cores, reads barely slowed down, but writes fell about 30 times and each write call
took about 100 times as long as a read. So this is not simply a lack of CPU. Two explanations
fit, and neither is proven:

- Writers wait for the lock. But Go's read-write lock stops new readers once a writer is
  waiting, so readers can't starve a waiting writer for long.
- A writer woken when the lock frees up waits for a turn on a core, while 8 busy goroutines
  share 2 of them. The mean write call is about two of Go's 10 ms scheduling slices.

The counters measured whole calls, so they can't tell lock waiting from waiting for a core.
The baseline measures this with the mutex profile.
(Saved as `evidence/2026-12-20/c2-probe-16cpu-race.txt` and `c2-probe-2cpu-race.txt`.)

**What changed:** the test moved, unchanged and at full size, to a file built only with the
`long` tag, and CI runs it in its own job with a 40-minute limit. Both test jobs still fail
on a skipped test (`evidence/2026-12-20/c3-skip-gates.txt`). The index's locking is not
changed yet.

**Input for the load generator and the baseline:** update latency may suffer badly while
queries are running, on machines with few cores. Measure update latency under query load,
and at a small core count, before deciding whether the single lock needs to change.

One thing that cost me saved output: WSL clears `/tmp` when it shuts down after being idle.
The planted-bug runs were repeated, and evidence is now saved outside WSL straight away.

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

## 2026-12-20: end of session

- **CI:** green on all three pull requests. The race-detector test job took 10 min 18 s on
  #2 and 8 min 23 s on #3, both of a 15-minute limit. Every other job took under 2 minutes.
- **Local memory:** WSL had about 6.4 GB available before each heavy step. The largest
  peak was the vulnerability scan, at about 0.96 GB. The race-detector tests peaked at
  263 MB, and the restored concurrency test at 118 MB. Peaks were read from
  `/usr/bin/time -v` and are saved with the evidence.
- **Not yet done:** the load generator (PR 4) and the baseline measurements (PR 5).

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
- [loadtest.sh](../tools/loadtest.sh) starts a fresh `indexd` and the generator, each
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

## 2026-12-20: end of the load-generator session

- **CI:** green on all four pull requests. Go is now installed in CI from `go.mod` and
  checked against `tools/go.sha256`. The concurrency test runs in its own job: 8 min 46 s
  to 8 min 48 s of a 40-minute limit. The main test job now takes under 2 minutes.
- **Local memory:** WSL had about 6.4 GB available before each heavy step. The largest
  peak was the vulnerability scan, at about 1.07 GB. A load-generator proof run (server and
  generator together) peaked at 269 MB, and the race-detector tests at 269 MB.
- **Next:** the baseline. Before it, decide whether update latency under query load needs
  a change to the index's single lock: the concurrency test showed writers waiting behind
  readers on 2 cores.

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

## 2026-12-21: does the server's timer see lock waits?

The lock rule is decided on the server's own call times, so they must include time spent
waiting for the index lock. To show it, a build with the `faultinject` tag can hold the
index's read lock at intervals, as a slow query would (`-fault-read-hold-every`,
`-fault-read-hold-for`). A normal build doesn't contain it; a test checks the symbol table.

Two tests under the tag (run in CI) check that an update waits for a held lock, and that the
server's call time includes that wait. With the hold made to take no lock, both fail.

### Prediction, written before the run

The lock is held for 50 ms every second. An update arriving at a random moment finds it
held with probability 5%, and then waits between 0 and 50 ms, evenly spread. So the share
of updates waiting longer than w is (50 ms − w) / 1,000 ms, which gives a p99 wait of 40 ms
and a p99.9 wait of 49 ms, on top of the normal call time.

### Result

35 s runs, the first 5 left out, from commit `ec19aa2` with no uncommitted changes: 10,000
vehicles, 2,000 updates/s in batches of 10 (6,000 update calls measured), 500 queries/s at
k = 10, `indexd` on CPUs 0–3 and the generator on 4–7, mutex profile on in both runs. Both
runs were valid, and the update stream never hit its in-flight limit.

| UpdateLocations | Server p99 | Server p99.9 | Generator p99 | Generator p99.9 |
|---|---|---|---|---|
| Without the holds | 0.12 ms | 0.21 ms | 1.6 ms | 2.0 ms |
| Holding the read lock 50 ms every 1 s | 40.2 ms | 50.0 ms | 40.5 ms | 49.1 ms |
| Predicted with the holds | 40 ms + 0.1 | 49 ms + 0.2 | | |

The server's p99 rose by 40.1 ms, as predicted. Its bucket at p99 spans 36.2 to 43.1 ms.
So the server's timer sees lock waits, and the baseline can use it for the rule.

Queries waited too: FindNearest's server p99 rose from 0.13 ms to 37.3 ms, although
queries only read. Go's read-write lock makes new readers wait once a writer is waiting,
so one slow reader holds up the next writer, and every reader after it.

### What the mutex profile shows

I expected the profile to blame the planted reader. It didn't. Of 25.2 s of waiting in the
measured 29.5 s, it charges 1.4 s to the reader (`HoldReadLock`) and 23.8 s to updates
releasing the lock (`Index.Apply`).

Go charges a wait to whoever's unlock ends it. The reader ends only the first waiting
update's wait at each hold: 30 holds of about 47 ms, which is the 1.4 s. The updates queued
behind that one, and the queries queued behind them, are let go by the updates' own unlocks,
so those waits are charged to `Apply`. Without the holds, the profile showed 19 ms of waiting
in all.

So the profile shows *where* time is lost to waiting, here the index lock, but not *who
started* the queue. That is enough for the check the rule needs: whether time goes into
waiting for the index lock at all.

## 2026-12-22: foundations, changes after an automated review

An automated review of the foundations pull request found these, and they are fixed here:

- **API, before any client exists:**
  - `lat` and `lng` are now `optional` in `LocationUpdate` and `FindNearestRequest`. In
    proto3, a missing `double` reads as 0, so an update without a position would have been
    taken as a fix at 0°, 0°. Now a missing position can be refused.
  - `NearbyVehicle.updated_at` is now `event_time`: it is the vehicle's own time, not the
    time the index changed. A later freshness measure must not mistake one for the other.
  - The limits are part of the contract: at most 1,000 updates per request, k from 1 to
    100, both refused with `INVALID_ARGUMENT` beyond that. A batch is applied in order.
  - `vehicle_id` lengths count Unicode code points, not bytes.
- **Link check:** it missed links with a title, links in angle brackets, reference
  definitions, and HTML `href` and `src`. It now checks all of them, and reads file names
  with `git ls-files -z`. Proof: each of five broken forms fails it
  (`evidence/2026-12-22/proofs-pr1b/links-*.txt`).
- **Generated code:** `buf generate` never deletes a file, so generated code left over from
  a deleted `.proto` passed the check. [check-generated.sh](../tools/check-generated.sh) now
  also fails on a generated file without its `.proto`
  (`evidence/2026-12-22/proofs-pr1b/generated-orphan.txt`).
- **CI on main:** a newer run cancelled an older one on `main` too, so a commit on `main`
  could end up without a complete run. Only pull-request runs are cancelled now.
- **Go's path in CI:** `$HOME/go/bin` was added after the checked Go, and could have put a
  different `go` first. Nothing needs it, so it is gone.

Two findings are answered rather than changed:

- `tools/testgate` judges "no test ran" over the whole run, not per package, because CI
  also runs filtered subsets in which most packages match nothing. Its comment says so.
- Pushes to branches other than `main` and `phase0/**` get no push run. Pull requests run
  every job anyway, so nothing goes unchecked.

## 2026-12-22: the index, changes after an automated review

An automated review of the index pull request found these, and they are fixed here:

- **Planted-fault proofs:** every check of this pull request was run at its final commit in
  a throwaway clone. Each check had to pass on the clean commit and fail with the fault
  planted (`evidence/2026-12-22/proofs-pr2`, and `proofs-pr2b` for the fixes below):
  - the nearest-k search stopping at k, a halved cell reach, and reversed tie-breaking;
  - an equal or an older seq accepted, a moved vehicle left in its old cell, and a wrong
    count of available vehicles;
  - out-of-range positions and resolutions accepted;
  - **the race detector, with the lock removed from `Nearest`:** the outline's
    "unsynchronised map access";
  - the fuzzer finding an out-of-range latitude that the seed inputs alone don't catch;
  - `fuzz.sh` with no fuzz target, and the long job with its test skipped or renamed.
- **One check failed its proof:** with the Earth's radius changed from H3's 6,371,007 m to
  6,378,137 m, the distance tests still passed, because their expected values were computed
  from the same constant. They are now written out, and a new test compares every distance
  with H3's own.
- **Invalid UTF-8 in a vehicle ID** was accepted, but protobuf can't send it back, so one
  such vehicle would have broken every query that found it. It is now refused.
- **The cell-reach test checked only cell corners.** It now also checks 200,000 random points
  per resolution, 24,000 of them crowded around the 12 pentagons. Each point must lie within
  the limit of the center of the cell H3 puts it in.
- **Tests that could pass without testing their claim:**
  - The cell-edge test now checks that the vehicle really is across the edge, and that the
    search really goes ring by ring.
  - The far-away search must finish within 10 seconds, or it fails instead of hanging.
  - The fuzz test now expects the one right error, in the documented order of the checks.
- **Names:** `UpdatedAt` is now `EventTime`, as in the API. It is the vehicle's clock, not
  the index's.
- **CI:**
  - `fuzz.sh` no longer skips a package whose tests don't build.
  - The test and fuzz jobs keep their failing inputs when they fail, so a failure can be
    replayed.
- **Wording:**
  - The 5-minute figure for 2 cores is an estimate.
  - "The answers are right" is now "strong evidence".
  - "Writers wait behind readers" is now one of two unproven explanations.

Answered rather than changed:

- **Counting rejected updates** (Phase 0's failure test) is the server's job, in the next
  pull request. The index only reports why it refused an update.
- **The long job can't pass by running nothing:** `testgate` fails when no test passed,
  shown with the test renamed (`proofs-pr2b/long-job-renamed.txt`).
- **The `faultinject` build tag in `.golangci.yml`** is used by the load generator's pull
  request. It stays so that the lint covers those files.

## 2026-12-22: the server, changes after an automated review

An automated review of the server pull request found these, and they are fixed here:

- **Undecodable requests weren't counted.** gRPC decodes a request before any interceptor
  runs, so a request it can't decode (invalid UTF-8 in a string, corrupt bytes, over 4 MB)
  never reached the metrics. Calls are now timed by a stats handler, which sees every call
  from its arrival to its response, with the status code gRPC gave it. A test sends raw
  bytes with invalid UTF-8 and finds the call counted. The time now includes decoding and
  encoding, which the interceptor left out. The method label only takes the API's own
  names, so made-up names from a client can't add series.
- **An unknown `status_hint`** (proto3 enums accept any number) was taken as "not
  available", and the vehicle vanished from queries without anything being counted. It is
  now refused as `invalid_status`.
- **A missing position** is refused (`invalid_position`), now that the API can tell it from
  0, 0. So is a query without one.
- **Event times before the year 2000** are refused as `invalid_event_time`: a clock that was
  never set, or a default such as 1970.
- **If the index ever refused an update that the server's checks accepted,** the whole batch
  failed with `Internal`, after part of it was applied. Such an update is now rejected on
  its own with the index's reason. A fuzz test checks that it can't happen: anything the
  checks accept, the index accepts (1.6 million inputs in 20 seconds, no failure).
- **Buckets:** doubling buckets can't tell whether a p99 is under 20 ms, and the range in
  these notes was wrong (it ended at 1.6 s). The buckets are now 19% apart, from 50 µs to
  about 2.8 s, and 20 ms and 50 ms, the outline's targets, are bounds themselves.
- **Shutdown:**
  - `healthy.Shutdown()` was followed at once by the graceful stop, so no health check
    could see NOT_SERVING. `-shutdown-drain` now keeps answering for a set time first.
  - A stop that has to cut off calls exits with an error instead of "stopped".
  - A second SIGINT ends the process at once.
- **A bug the new shutdown test found:** an open health `Watch` stream counts as a call in
  progress. Graceful stop waited the full 10 seconds for it, cut it off, and exited with an
  error, so any client watching health turned every shutdown into a failure. Watch streams
  now end when the drain is over.
- **Labels:** the method label is the full method name in both metrics, so they can be
  joined. An enum value without a name becomes `unknown` instead of crashing the server.
- **Tests:**
  - every refused request is also timed with code `InvalidArgument`;
  - the default addresses are 127.0.0.1;
  - health shows NOT_SERVING while calls are still answered.
- **Smaller fixes:**
  - The default metrics port is 9095, not Prometheus's own 9090.
  - The gRPC listener is closed if the metrics one fails.
  - The `DROP_REASON_DUPLICATE` comment no longer claims that equal seqs mean the same update.

Answered rather than changed:

- **A call in progress finishing during shutdown** needs a call held open on purpose. The
  load generator's pull request adds fault injection that can do that, and tests it there.
- **The tests that send SIGTERM** are built only for Linux and macOS: Windows can't send it.
  CI and the local builds run on Linux, so they still run everywhere they did.
- **The handlers ignore their context.** A call takes microseconds under one lock, so
  checking for cancellation would cost more than it saves.
- **Whole requests are refused for:** a batch over 1,000; k outside 1 to 100; and, for
  queries, a missing or invalid position (`invalid_position`), which the list above left out.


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

## 2026-12-22: the baseline, results

### Runs that don't count

Of the first 22 runs, from 09:15 UTC, only the first is in the results. From the second
on, each result named the server's commit "with uncommitted changes". The runner wrote its
result files into `bench/results`, inside the repo, and rebuilt `indexd` before each run,
and Go counts untracked files as uncommitted changes. So none of those runs could show which code
produced it (see the lesson
[Result files made every build look uncommitted](lessons-learned.md#result-files-made-every-build-look-uncommitted)).
A first verdict on the profiling overhead, from six of those runs, is withdrawn with them.

A run built from a separate copy of the commit, made to avoid this, carried no commit at
all, because the copy had no git history. A last run, at 09:54, was marked uncommitted for
another reason: the AI tool running the baseline edited a file in the repo while it ran,
and the next build caught the change. Only the server's commit carried the mark, not the
generator's, because the two are built one after the other.

Since then:

- the results stay outside the repo while the runs go on, and are copied in after a full
  run;
- `baseline.sh` refuses to start on a tree that isn't clean, and stops if the tree or the
  commit changes during the runs;
- after each run, and before reusing a saved run, it checks that the generator and the
  server name the same clean commit, without fault injection. A run that fails this is set
  aside as evidence, and the script stops;
- `summarize.py` refuses to summarise a result that fails the same check.

The 23 runs set aside (the 21 mislabelled, the one without a commit and the one dirtied
during the runs) are in my evidence folder (`evidence/2026-12-22/baseline-dirty-label`).

**What the results come from.** 64 runs over 22 settings, built from five commits:
`e07b338`, `d938d15`, `fcb33bd`, `20ffc7a` and `1a1849f`. Between those commits, nothing changed in
`cmd/`, `internal/`, `api/`, `go.mod`, `go.sum` or `tools/loadtest.sh`, which the script
checks before it reuses a run.

### A change to how the lock rule is read

While fixing the runner, I found that `summarize.py` would have called the lock rule
inconclusive in exactly the case its first condition is meant to catch. A run that sends
less than 99% of its updates is invalid, and the code required three valid runs on each
side before it looked at either condition. The order is now:

1. held-back updates on either side make the rule inconclusive, as decided on 2026-12-21;
2. condition 1 reads the share of updates sent from every run, valid or not;
3. condition 2, which reads the server's times, needs three valid runs on each side and
   5,000 update calls in every run.

The conditions themselves, as written on 2026-12-21, are unchanged. The change was made
when the first clean lock-rule runs were already saved; all of them sent every update and
none held updates back, so it does not alter their verdict. `bench/test_summarize.py` now tests both conditions and every way the
rule can be inconclusive, and each of those tests was shown to fail with its fault planted
(`evidence/2026-12-22/proofs-pr5`).

### Every setting

All settings had three valid runs, except the single run of `overhead-4cpu-queries-noprof`
(valid) and the last update-rate step (one of three valid). Latencies are medians of the
valid runs; the generator's lag is the median of every run. The full tables are in
[`bench/results/phase0/summary.md`](../bench/results/phase0/summary.md), generated from the
run files beside it. The common settings: 70 s runs, the first 10 s a warm-up; 10,000
vehicles; updates in batches of 100; evenly spaced arrivals unless stated; at most 256
calls in flight per stream; `indexd` on CPUs 0–3 (0–1 where stated) and the generator on
CPUs 4–7 of 16, under WSL, over 127.0.0.1. These are the virtual CPUs of WSL's VM, pinned
with `taskset`; WSL reports two threads per core, and CPUs 0 and 1 are the two threads of
one core, so "2 CPUs" is one core with both its threads, and "4 CPUs" two cores. Times in
ms. The server's times are estimated within histogram buckets about 19% wide.

**Profiling overhead: small.** The mutex profile changed no server p99 by more than
0.012 ms (limit 0.1 ms), less than the width of a histogram bucket: on 2 CPUs, updates 0.40 with it and 0.40 without, queries 0.12 and
0.13; on 4 CPUs, updates 0.39 and 0.40, queries 0.15 and 0.15.

**The lock rule: does not trigger, on either CPU setting.** At 10,000 updates/s with the
mutex profile on, every run sent all of its updates (condition 1 not met), and no run hit
the in-flight limit or had fewer than 6,000 update calls.

| Server CPUs | Server update p99 without queries | With queries | Ratio | Generator p99 without / with |
|---|---|---|---|---|
| 2 | 1.27 | 0.40 | 0.31 | 4.89 / 1.64 |
| 4 | 1.28 | 0.40 | 0.31 | 4.92 / 1.67 |

Updates were *slower* without queries, so the ratio is 0.31, not above 3. That side is
inflated by the light-load effect described below, so the ratio is not a clean comparison.
The firm reason is the floor: with queries, the update p99 was 0.40 ms, far below 5 ms.
The single read-write lock stays, and these numbers are the reason.

**Nearest-k latency by k,** at 2,000 queries/s with 10,000 updates/s, from each request's
scheduled time:

| k | p50 | p99 | p99.9 | Server p99 |
|---|---|---|---|---|
| 1 | 0.68 | 1.46 | 1.77 | 0.08 |
| 5 | 0.70 | 1.47 | 1.74 | 0.10 |
| 10 | 0.71 | 1.47 | 1.82 | 0.13 |
| 50 | 0.78 | 1.55 | 1.93 | 0.32 |

The server's own p99 grows with k (0.08 to 0.32 ms; the three runs of k = 50 lie at 0.31
to 0.32). The generator's p99 moves less: 1.44–1.46 ms over the three runs at k = 1,
1.54–1.55 at k = 50. Most of it is outside the server (see below).

**Other settings at k = 10:**

- without updates: p99 1.39, p99.9 1.60, server p99 0.05;
- Poisson arrivals: p99 1.48, p99.9 1.89, server p99 0.14;
- resolution 8: p99 1.49, server p99 0.20 (runs 0.19–0.21); resolution 10: p99 1.48,
  server p99 0.11 (0.10–0.12), against 0.13 (0.13–0.16) at 9. At the generator, 9 and 10
  overlap (1.46–1.49 and 1.47–1.49 ms). Resolution 9 stays the default: 10 was faster on
  the server by about one histogram bucket and no faster end to end, and its cells cover
  a seventh of the area, so a search in a sparse area needs more rings of cells (reasoned,
  not measured here).

**Update throughput.** The update rate doubled from 20,000 updates/s until a step failed:

| Updates/s asked | Valid runs | Applied/s | Server update p99 | Query p99 | Generator lag p99 |
|---|---|---|---|---|---|
| 10,000 | 3 of 3 | 10,000 | 0.41 | 1.47 | 1.17 |
| 320,000 | 3 of 3 | 319,998 | 0.39 | 1.47 | 1.17 |
| 640,000 | 3 of 3 | 639,998 | 0.27 | 0.58 | 0.17 |
| 1,280,000 | 3 of 3 | 1,279,987 | 0.40 | 0.78 | 0.21 |
| 2,560,000 | 1 of 3 | 1,919,466 | 25.9 | 7.38 | 608 (all three runs) |

The highest rate kept up with is **1,280,000 updates/s** (12,800 calls/s of 100), on 4
CPUs, with 2,000 queries/s alongside. At 2,560,000, the runs sent 98.99%, 96.42% and 99.05% of
their schedule (rounded down; the latencies and applied updates in the table are the one
valid run's). The evidence points to the server as the limit rather than the generator:
the update stream hit its in-flight limit about 1.36 million times per run, the server's
own update p99 rose to 26 ms, and the generator's query lag stayed at 1.0 ms. The
generator's CPU use was not measured on its own. The generator sent about 25,300 calls/s,
about 2.53 million updates/s, and each was answered OK. The server's counters show about a
quarter of the updates dropped as older than the vehicle's last `seq` (37.6 million of
152.6 million in run 1). At 256 updates per vehicle per second, with up to 256 calls in
flight, batches likely overtook each other on the way; that is not shown directly. A fleet of 10,000 sends 10,000 updates/s; this rate is a measure of the index, not
a realistic load.

### Most of the latency at light load is outside the server

At the headline setting, the generator measures a query p99 of 1.47 ms, but the server's
own p99 is 0.13 ms, and the generator's lag (how late a request leaves against its
schedule) is 1.12 ms at p99. When the machine is busier, all of these fall: at 640,000
updates/s the query p99 is 0.58 ms and the lag 0.17 ms. Without queries, updates are slower
than with them: the server's update p50 is 0.73 ms against 0.13 ms.

**Likely explanation, not reproduced:** on a lightly loaded machine, CPUs go idle between
requests, and waking a thread on an idle CPU (here under WSL's virtual machine) takes
around a millisecond. A busier machine keeps its CPUs awake. I have not measured wake-up
times or changed the power settings to test this. What it means for the numbers: at light
load, the measured p99 is mostly this effect and the generator's own lag, not the index,
and that is the regime of the outline's 2,000 queries/s.

### Proposed revised targets

The outline asks for the section 2 targets to be revised after Phase 0. These are
proposals; the outline stays as it is until I approve them.

| Area | Now | Proposed | Why |
|---|---|---|---|
| Location updates | 10,000 updates/s | Unchanged: 10,000 updates/s, plus: the index tier keeps up with 100,000 updates/s | One process kept up with 1,280,000 updates/s, 128 times the fleet's rate. 10 times the fleet's rate leaves room for replication, sharding and the network, none of which is measured yet |
| Nearest-k query | p99 under 20 ms, p99.9 under 50 ms at 2,000 queries/s | p99 under 10 ms, p99.9 under 25 ms at 2,000 queries/s, end to end through the gateway | One process gave p99 1.47 ms and p99.9 1.82 ms, of which the server's own p99 was 0.13 ms. The gateway hop, the fan-out across shards and the network between AZs (about 1–2 ms a round trip, anticipated, not yet measured) are still to come. Halving the targets keeps a margin for them; anything tighter would be a guess |
| Assignment, failover, AZ loss, split, upgrade | as in the outline | Unchanged | Phase 0 measured none of them |

### Changes to the plan

- **The update-rate steps** were planned to double until a step failed. The script first
  had a fixed list that ended at 1,280,000 updates/s, which the server still kept up with.
  It now doubles up to a cap of 40,960,000 updates/s, to stay bounded; the steps stopped
  at 2,560,000. The added step ran at `1a1849f`, with the same code.
- **The 4-CPU overhead check** compares run 1 with run 1, as planned (one run without the
  profile). Both runs were valid.

## 2026-12-22: Phase 1, the assignment state machine

Phase 1 builds one replicated assignment shard. This first part is the state machine the
Raft group will replicate, in `internal/assign`, on its own, with no Raft and no I/O. The
Raft node, the write-ahead log and the measurements come next.

### What it holds

- **Vehicles:** status (`available`, `assigned`, `offline`), the status it last reported,
  a version, the active assignment, its lease expiry, the latest fencing token, and the
  highest location `seq` applied. The version rises with each change of status or assignment. A location update
  that changes neither leaves it alone, so that a vehicle reporting its position every
  second does not make every assign fail on a stale version.
- **Assignments:** ID, idempotency key, rider, vehicle, fencing token, creation time, lease
  expiry and state (`active`, `completed`, `expired`).
- **Idempotency keys:** the first successful result of each key.
- **The time:** the latest time of any valid command, whether it succeeded or not, and the
  timing rules (lease, key retention, maximum clock skew), which a snapshot records.

### Commands

| Command | Does | Refused with |
|---|---|---|
| UpdateVehicle | Applies a location's `seq` and status hint; creates the vehicle the first time. The hint can make a vehicle available or offline, never end an assignment; one that arrives during a ride is kept, and the vehicle takes it when the ride ends | `invalid`, `stale_seq` if the `seq` is not newer |
| Assign | Gives the vehicle to the rider, if it is available at the expected version. A retry of a key that succeeded returns the original result, marked as a retry, with the assignment as it is now | `invalid`, `not_found`, `conflict` |
| Complete | Ends an active assignment, frees the vehicle | `invalid`, `not_found`, `stale_token`, `not_active` (also once its lease has lapsed) |
| Renew | Extends an active assignment's lease | `invalid`, `not_found`, `stale_token`, `not_active` (also once its lease has lapsed) |
| Expire | Ends assignments whose lease has lapsed; forgets old keys and ended assignments | `invalid` |

Every command carries its time (`At`), from the replica that proposed it. Replicas never
read their own clocks, so all of them reach the same state from the same log, and a
simulation can replay it. Each kind of command carries only its own fields.

### Decisions

- **The machine's time never goes back.** Commands are proposed by whichever replica
  leads, and clocks differ, so a command can carry an earlier time than one before it. The
  machine keeps the latest time of any valid command, refused or not, and applies every
  command at that time or its own, whichever is later. A renewal from a clock that is
  behind can't shorten a lease, and an assignment is never dated before one made earlier.
  This is the outline's "leases use monotonic time".
- **One command moves the time forward by at most one lease.** A leader whose clock is
  far ahead (a wrong NTP step, say) would otherwise end every ride with a single command,
  and the time could never come back. With the cap, a run of commands from that clock
  still moves time on, but one bad command can't jump it hours ahead. The first command
  sets the time freely, since there is nothing before it to compare with.
- **A refused command still records its time.** Otherwise a stream of refused commands
  would leave the time behind, and whether a later command found a lease lapsed would
  depend on which earlier ones happened to succeed.
- **The clock skew is a number: 1 s by default** (`MaxClockSkew`). A lease lapses only once
  the time is at or past its expiry plus the skew, so a leader whose clock is fast by up to 1 s
  does not end a ride early; keys and ended assignments are kept for the retention plus the
  skew. If a clock is off by more, a lease can end early, but fencing tokens still refuse
  the old holder, as the outline's assumption says. The skew must be shorter than the
  lease. Renew and Complete refuse a lease that has lapsed even before an Expire has run,
  so whether a ride is over doesn't depend on when Expire commands come.
- **Only a success is remembered under an idempotency key.** The gateway keeps one key per
  ride request while it tries candidates in distance order. If a conflict were remembered,
  the request could never move on to the next vehicle. Once one assign succeeds, every
  retry with the key gets the original result back, as the outline says, whatever vehicle
  it names. The result is marked as a retry and also carries the assignment as it is now,
  so a late retry can see that a ride is completed or expired instead of taking it as
  current. (An earlier draft returned `not_active` for an ended ride instead; the second
  review found that breaks the outline's "returns the original result", so it was
  reverted.) Once the key's retention has passed and the ride has ended, the key is
  forgotten and the same request is a new one. This holds
  within one assignment shard. Phase 2 shards the tier by vehicle, and then one request
  trying vehicles in two shards could succeed in both. One answer is for the gateway to
  keep, per key, the shard where it first succeeded; the choice is made at the start of
  Phase 2, with the options and their trade-offs written down then.
- **A result is the caller's copy.** What a command returns, and what a key stores, are
  copied, so a caller changing a result can't change the state or a replica's snapshot.
- **A key reused for another rider, or another assignment, is refused** as `invalid`. That
  is a client bug, and returning someone else's assignment would hide it.
- **Fencing tokens are per vehicle:** each assignment of a vehicle gets the vehicle's last
  token plus one. A complete or renew must carry the vehicle's current token, so a caller
  acting on an older assignment changes nothing (invariant 6).
- **A key is kept past its retention while its assignment is active.** Otherwise a ride
  renewed for longer than the retention could be assigned a second time by a late retry
  (invariant 3).
- **Numbers are checked against their limits.** The lease and the retention are each at
  most half the 64-bit range, and a command's time at most the range less the longer of
  them plus the skew, so no time plus a lease can overflow. A version, a fencing token or
  the assignment counter at its 64-bit limit is refused in a snapshot, since the next
  change would wrap it to zero.
- **The log index is checked:** an entry at or below the last applied index is refused
  (`ErrAlreadyApplied`), as is one that skips ahead (`ErrGap`). A replica replaying its log
  after a restart must not apply an entry twice.
- **Each command carries only its own fields.** A field its kind does not use must be empty,
  and every ID it uses must be valid UTF-8, at most the maximum length. Fuzzing found a
  complete with invalid UTF-8 in its unused vehicle ID: it was accepted, but JSON replaces
  invalid UTF-8, so the log entry would not decode to the command that was applied. With
  this rule, a command that is not refused encodes and decodes to itself. The encoder also
  refuses invalid UTF-8 in any ID, so a proposer finds out before the entry reaches the log.
- **Every replica must use the same timing rules.** A snapshot records them, and Restore
  refuses a snapshot made with others: replicas with different leases would end rides at
  different times and diverge. Changing them later must be a command in the log, so that
  every replica changes at the same point.
- **Commands and snapshots are versioned JSON, in one canonical form.** A command is
  accepted only in the exact bytes the encoder writes, so trailing data, unknown fields,
  field names in another case and fields given twice are all refused. Every new kind of
  command or field needs a new command format. A snapshot is restored only if it passes
  the state's own checks and encodes back to the same bytes, so a snapshot that breaks the
  state's rules is refused rather than served. Damage that keeps the rules (a lease expiry
  moved within its allowed range, say) can't be seen this way; the Raft layer's checksums
  are what catch it.
  JSON is slower than a binary encoding; this is measured with the snapshot time in the
  Raft part, and changed then if it matters.

### How it is checked

- **Invariant 1** (at most one active assignment per vehicle): `Check`, after every command
  applied through the tests' helper (all but the log-order test, which only checks the
  index), and on every restored snapshot.
- **Invariants 3, 4 and 6**, and "a command that does not succeed changes nothing but the
  time": a `rapid` property test over random sequences of up to 200 commands on three
  vehicles, five keys and two riders, from clocks off by up to 20 ns either way, with a
  long gap one time in ten so leases lapse and keys are forgotten. After each command it compares
  the machine with a model: a second, plain statement of the rules in the test, sharing no
  code with the machine, that says what the command's code must be and what every record
  and the time must be after it. A snapshot taken at a random step must restore to a
  machine that gives the same results from there on. Every test run tries rapid's default
  100 sequences; CI's long job tries 10,000 (77 s with the race detector on my 2-core
  WSL machine).
  The model states the same rules as the machine, written apart from it, so it catches
  slips in the code, not a rule that is wrong; checking the rules themselves is the job of
  the TLA+ model in the outline's section 7, which is not built yet.
- **Fuzzing:** `FuzzApply` (any command, on a machine with an assignment; the encoder must
  refuse it, and then the machine too, or it must survive encoding), `FuzzDecodeCommand`
  (any bytes as a log entry) and `FuzzRestore` (any bytes as a snapshot; a snapshot
  accepted must then take an update and an assign on every vehicle, a renewal and a
  completion of every assignment, a retry of every key and Expires far ahead, without
  breaking its rules).
- **Bad snapshots:** one test per damage (a dropped record or key, a freed vehicle, a
  counter or the time set back, a key that names another rider, other timing rules,
  values out of range, and so on), each refused with the expected error.

### What the Raft node must do with it

These are requirements on the next part, written down here so it can't miss them:
- Every replica, the leader included, applies the command decoded from the committed log
  entry, never the one it proposed from memory.
- An entry that does not decode (a newer format during an upgrade, or damage) stops the
  replica. Skipping it would make that replica diverge.
- The leader proposes Expire often enough that ended rides and old keys don't pile up:
  every second is the starting point, to be measured.
- Every replica builds its machine with the same timing rules, and a replica replaying
  its log from the start must use the rules the log was written with. The rules are not
  in the log yet, so a node started with other rules would diverge without an error; the
  Raft node must refuse to start then (for example, by recording the rules in the first
  entry or in its state directory and checking them at start).
- The leader dates each command from its own clock but must not propose with a time far
  from the machine's: the cap limits the harm of one bad command, not of a clock that
  stays wrong. A leader whose clock is more than the skew ahead of the last applied time
  logs it and counts it in a metric.

### Who wrote it

The outline says the assignment state machine is written by hand. An AI tool wrote this
one, with its tests. It goes into main only after the automated merge gate, without review
by me. That is recorded in [lessons learned](lessons-learned.md#who-did-what); whether it
stays, or is rewritten by hand, is my decision for later.


## 2026-12-22: Phase 1, the write-ahead log

The second part of Phase 1 is the replica's write-ahead log, in `internal/raftnode/wal`,
on its own: the Raft node that uses it comes next. It keeps what Raft needs across a
restart: the log entries, the hard state (term, vote, commit index) and the latest
snapshot.

### How it works

- **Segments of frames.** The log is a directory of segment files. Each write the log
  makes is one frame: a header, then its records. The header holds the body's length, a
  CRC-32C of the body, and a CRC-32C of the length with the segment's number and the
  frame's offset, so a frame is valid only at its own place: a stale block of another
  segment can pass for one only if that segment had the same number, on a file system
  that shows old blocks after a crash (see "2026-12-22: the log, changes after a fourth
  review"), and a frame hidden in a client's data passes only if it was built for the
  exact segment and offset where it lands, which would make the replica refuse its log
  (a risk to availability, not to safety). `Save` writes its entries and the hard state
  as one frame and syncs the file before it returns, so nothing is acknowledged before
  it is on disk, and a crash leaves all of a `Save` or a torn frame. After 64 MiB, a new
  segment starts with a copy of the hard state and the snapshot's position, synced, and
  the directory synced. If a write or sync fails, the log cuts the segment back to its
  last synced end (or removes a new segment), because Linux may keep the failed bytes in
  its page cache marked as written, where a reopen in the same boot would read them and
  a later sync would report success without writing them.
- **Snapshots.** `SaveSnapshot` writes the snapshot to its own file under a temporary
  name, syncs it, renames it into place and syncs the directory; only then does it add a
  record naming it. The log never names a snapshot that is not on disk. The older
  snapshot is removed only after that record is synced. A snapshot raises the commit
  index to its own index: it holds only committed entries, and Raft can't restart from a
  commit index below its snapshot.
- **Compaction.** `Compact` writes a new base segment (the snapshot's position, the
  entries after it, the hard state) under a temporary name, syncs it, renames it and
  syncs the directory, then removes the older segments. A crash at any point leaves
  either the old segments or a complete base segment; `Open` starts from the newest base
  segment and removes the older ones.
- **Opening.** `Open` reads and checks the whole log before it changes anything. Then it
  repairs what a crash may leave (a torn last frame, a segment that was being created,
  files left by an interrupted snapshot or compaction) and syncs the last segment, so
  that what it returns is durable even if a killed process had left it only in the page
  cache. Raft treats what `Open` returns as durable, so it must be.
- **A missing log is an error.** `Open` creates a log only with `Options.Create`, and
  returns `ErrNoLog` otherwise. A replica that has run before and finds no log must not
  start again from an empty one, which could make it vote twice in one term. A new log's
  directory is synced in every directory above it, and its first segment is written
  atomically like a base segment, so a crash while a log is created leaves no log or an
  empty one, never a damaged one.
- **What Save accepts.** Raft's rules on what is stored are checked, on `Save` and again
  when a log is read back: entries follow on without gaps and in order, terms never go
  back, an entry that matches the log is kept as it is, a differing one replaces the
  tail from its index on, and that tail must not be committed. The term and the commit
  index never go back, and a vote cast in a term never changes. One rule of Raft's is
  not checked: that no entry or snapshot has a term above the hard state's. Within one
  `Ready`, a leader's snapshot is saved before the hard state that carries the new term,
  so the log can't tell that order from a mistake; the Raft library keeps the rule. A
  refused `Save` changes nothing. The checks look at the entries being saved and the
  log's entries next to them, so their cost grows with the entries saved, not with the
  log's length. (A first version checked on a copy of the whole log, so each `Save` cost
  time in the log's length; that was changed before the Phase 1 measurements.) An entry
  may hold at most 64 MiB and one `Save` at most 256 MiB; a snapshot has no limit. A
  failed write makes the log refuse every later call: the replica must stop and reopen
  it. If cutting back the failed bytes failed too, or if `Open`'s own sync fails, the
  error is `ErrUnsafe`: the replica must not reopen the log before the machine restarts.

### Decisions

- **My own log, not etcd's `wal` package or Pebble.** etcd's `wal` lives in the etcd
  server module and brings most of etcd with it; Pebble is a whole storage engine for
  what is an append-only file. The log here is about 1,000 lines, comments included,
  with no dependency, and the tests below are what make it trustworthy. Its plain types
  (entries, hard state, snapshot position) keep it independent of the Raft library's
  protobuf types; the Raft node converts.
- **What a crash may leave, and what counts as damage.** A crash during a write may
  leave any part of that one frame: cut short, with blocks never written (zeros), or
  with its later blocks written and its earlier ones not. It can't leave a valid frame
  after it, because the log writes the next frame only once this one is synced. So in
  the last segment, a frame that fails is a torn write if no valid frame follows it, and
  `Open` drops it: it was never acknowledged. Anything else, such as a failed frame with
  a valid one after it, a damaged older segment, an empty segment that is not the last,
  a log whose only segment holds no valid frame, a gap in the segments' numbers, an
  unknown file (any temporary file but the log's own included), snapshots with no
  segment, or a damaged snapshot, stops `Open` with `ErrCorrupt` and a message that says
  what is wrong, and changes no file. Dropping a write that was acknowledged could make
  a replica forget a vote or a committed entry and break Raft's safety. A replica that
  can't open its log must be rebuilt from the others.
- **The limits of that rule.** Damage to the last frame of the last segment looks the
  same as a torn write, so that frame would be dropped although it was acknowledged. A
  lost last segment, or lost segments before the newest base, can't be told from a log
  that never had them. The outline's failure model is crash-stop, without disk damage.
  Disk damage of that kind is for a lower layer, and the other replicas still hold the
  entries.
- **Entries are kept in memory too**, after the snapshot, to check each `Save` and to
  write the base segment. The Raft node keeps them in its own storage as well, so memory
  holds the log twice until a snapshot.

### How it is checked

- **A crash file system.** The tests run the log on an in-memory file system that can
  lose power or have its process killed. A killed process loses nothing: the kernel's
  page cache keeps what was written, synced or not. A power cut keeps what each file
  synced, plus a random part of what it wrote after, with random 512-byte blocks of that
  part zeroed, as a disk may write some blocks and not others. For each directory it
  keeps the changes (files created, renamed or removed, directories made) synced before
  the cut, plus the first few of the later ones, in order, as a journaling file system
  may write them out before it is asked to. A file whose directory was never synced is
  lost, and so is a directory whose parent is lost. A sync can fail with an I/O error:
  its bytes still read back and a later sync reports success, but a power cut zeroes
  them, as on Linux. A call can be cut short by the power; a cut write keeps half its
  bytes, and a cut create, rename or remove may or may not have happened.
- **The crash property test** (`TestCrashKeepsWhatWasAcknowledged`, rapid): random
  sequences of saves (new entries, replaced tails, new terms and votes), snapshots (of
  committed entries, a leader's past the log's end, and a leader's that disagrees with
  an entry not yet committed) and compactions, with small segments so that segments
  rotate, and a small frame limit so that a base segment takes several frames, as a
  large log's does. (With one frame, a base segment torn by a crash is dropped whole, so
  a test with only small logs could not tell whether `Compact` writes it atomically.)
  The process is killed or the power cut after some calls and during others, and
  sometimes during the next `Open` too. After each reopen, the log must hold exactly
  what was acknowledged; after a call that was cut short, the state before it or after
  it, and nothing in between. After a kill, a power cut must then lose nothing `Open`
  returned. Every test run tries rapid's default 100 sequences; CI's long job tries
  10,000 (about 19 s with the race detector, the build included, in a local WSL run the
  AI tool made).
- **Unit tests:** a round trip on the real file system and on the test one; a missing
  log refused, an existing empty directory not taken as a new log (added on 2026-12-22,
  in "my answers to the open questions"), and a new log's directory surviving a power
  cut; a crash at each call while a log is created, nested directories included, leaving
  no log or an empty one; a failed sync, of a `Save` and of a new segment, not trusted
  by a reopen in the same boot, and `Open`'s own failed sync returning `ErrUnsafe`;
  `Compact` cut short at each call, with base segments of several frames, leaving the
  log as it was; a valid frame inside a torn write, built for another segment at its
  exact offset or for this segment at another offset, not taken for one; hand-built
  segments with valid frames that break each rule `Save` keeps, and a bad header, format
  or record, each refused by `Open`; a replaced tail; each refused `Save` named, writing
  nothing (the files compared byte for byte) and leaving the memory as the disk; a torn
  last write cut short, zeroed from, or with one byte changed at every byte of it, and
  with its first bytes zeroed and its last ones kept; each kind of damage refused with
  its own message and no file changed; what `Open` returns surviving a power cut after a
  killed process; compaction; a leader's snapshot past the end and one that disagrees
  with the log, each raising the commit index; on the real file system, a file cut
  short, and a directory inside the log's directory refused.
- **Fuzzing:** `FuzzOpen` gives `Open` any bytes as a segment, with a snapshot file at
  any position. It must refuse them, or return a log that takes the next entry and
  reopens to the same state plus that entry.
- **Planted faults:** 48, each shown to fail a test (see the pull request). They are a
  missing file sync, directory sync (of the log's directory, its parent or a directory
  above) or rename sync; a `Save` written as two frames; a failed write not cut back, or
  a failed new segment not removed; a base segment, or the first segment, written in
  place; the old snapshot removed first; the snapshot recorded before its file; `Open`
  not syncing what it read; a missing log created anyway; a torn last write refused or
  kept; damage in an older segment, or before a valid frame, taken as a torn write;
  checksums, or a frame's segment or offset, unchecked; `Open`'s failed sync not
  reported as `ErrUnsafe`; a missing segment, an empty segment, a lone damaged segment,
  an unknown file or temporary file, snapshots with no segment or the base flag
  accepted; a directory inside the log's directory passed over; a second vote, a commit
  going back, a committed entry changed, a gap, entries out of order or a `Save` over
  the limit accepted; a matching entry truncating the tail; a refused `Save` that
  changes the memory; a snapshot that does not raise the commit index; and, when a log
  is read back, the hard state, entry or snapshot checks skipped, an unknown record, a
  header of another segment, another format or an oldest segment that is not a base
  accepted.

### What the Raft node must do with it

- Open the log with `Options.Create` only when the replica is new (it has no log and is
  joining for the first time); otherwise treat `ErrNoLog` like `ErrCorrupt`. "New" is
  said explicitly, by a flag or a bootstrap step, and never inferred from an empty or
  missing directory (decided on 2026-12-22: see "2026-12-22: my answers to the open
  questions"). A new replica whose first `Open` was cut short acknowledged nothing, so
  it may open again with `Options.Create`.
- In each `Ready`, call `SaveSnapshot` for a snapshot from the leader first, then `Save`
  with the hard state and entries, all before sending its messages. A `Save` of entries
  after a leader's snapshot needs the snapshot in the log first.
- Keep the cluster's configuration (Raft's `ConfState`) inside the snapshot's data: the
  log stores only the snapshot's index and term.
- Save at most 256 MiB at once, and entries of at most 64 MiB.
- Stop when `Save`, `SaveSnapshot` or `Compact` returns an error, and when `Open`
  returns `ErrCorrupt`, `ErrInUse` (another process has the log open) or an unexpected
  `ErrNoLog`; never carry on. On `ErrUnsafe`, do not reopen the log before the machine
  restarts: a restart of the container is not enough. The node writes a marker holding
  the kernel's boot ID and exits non-zero, and refuses to open the log while the marker
  matches the current boot. (This replaces "stop serving and wait", written here first;
  decided on 2026-12-22: see "2026-12-22: my answers to the open questions".)
- Take a snapshot and `Compact` at a size to be measured with the snapshot time (the
  Phase 1 measurements).
- The log syncs directories, which works on Linux, where the replicas run; the tests run
  on Linux in WSL and in CI.

## 2026-12-22: where Phase 1 stands

Phase 0 is not done under its own "done when": the section 2 targets proposed in
"2026-12-22: the baseline, results" still wait for my approval, and until then the
outline's section 2 is unchanged. Phase 1 work went ahead before that.

Two parts of Phase 1 are merged. An AI tool wrote both, and an AI tool merged each after
automated review, without my review:

- **The assignment state machine** (`internal/assign`): conditional assign on an
  expected version, idempotency keys whose retries return the original result, fencing
  tokens, and snapshots with a format version. Its property tests, fuzzing and planted
  faults are in "2026-12-22: Phase 1, the assignment state machine" and in its pull
  request. The outline says this code is written by hand, so keeping it means changing
  the outline's authorship rule (section 12); whether it stays, or is rewritten by hand,
  is my decision for later.
- **The replica's write-ahead log** (`internal/raftnode/wal`): entries, hard state,
  snapshot files and compaction on disk, with its crash tests, fuzzing and planted
  faults in "2026-12-22: Phase 1, the write-ahead log" and in its pull request.

Not started, in the outline's order:

- **The Raft node:** etcd Raft (`go.etcd.io/raft/v3`) on the log, a gRPC transport,
  three replicas and `cmd/assignd`, including taking the state machine's snapshots,
  sending and installing them, and compacting the log. It must do what the sections
  "What the Raft node must do with it" under "2026-12-22: Phase 1, the assignment state
  machine" and "2026-12-22: Phase 1, the write-ahead log" say. It also has these items
  from the log's reviews:
  - required in its pull request (decided on 2026-12-22: see "2026-12-22: my answers to
    the open questions"): the boot-ID marker that keeps the log closed after `ErrUnsafe`
    until the machine restarts, with a test of each path; and tests of the five
    record-level damage cases (a short entry, a snapshot record of the wrong size, a
    base flag above 1, each framing error, logs of several hand-built segments), which
    were written ahead of it: see "2026-12-22: the log, one error for each rule";
  - that the log's directory is on a local disk, and not the root of a volume, where
    `lost+found` would make `Open` refuse it;
  - the cluster configuration kept inside the snapshot's data.
- **The Phase 1 measurements:** commit latency with and without batching, assignments
  per second, and snapshot time, with the size at which to take a snapshot and compact.
- **The failure test:** an assign load generator and a history recorder (`check/`); kill
  the leader under load, measure write unavailability, check that no acknowledged
  assignment is lost, and check that a lagging replica catches up from a snapshot. Its
  known-bad inputs: a run where the leader is never actually killed, and one where the
  replica catches up from the log instead of a snapshot; the test must flag both.
- **The outline's checks (section 7) that this code needs:** Porcupine on the recorded
  histories, with a planted bug that skips the version check, and the TLA+ model of the
  assign protocol, checked with TLC, with a version without the version check.
- **The Phase 1 write-ups:** its sections in `docs/results.md`, and its entries in
  `docs/decisions.md` and `docs/lessons-learned.md` once the results exist.

## 2026-12-22: my answers to the open questions

The AI tool's summary at the end of the 2026-12-22 session, which is not in the repo,
left me nine questions; each heading below names one. These are my answers, and what
follows from each. The answers are mine. An AI tool wrote, from them, this entry, the
outline fix, the change to decision A1, the edits to earlier entries that point here,
and the test below, and ran the planted faults.

### The section 2 targets: not approved yet

The targets proposed in "2026-12-22: the baseline, results" stay proposals, and the
outline's section 2 is unchanged. Before I decide, here are the results they rest on,
and the update target stated precisely.

**The results the targets rest on.** All from "2026-12-22: the baseline, results" and
[`bench/results/phase0/summary.md`](../bench/results/phase0/summary.md): one `indexd`
process on 4 CPUs of WSL's virtual machine (2 where stated), the generator on 4 others,
over 127.0.0.1; 10,000 vehicles; updates in batches of 100; 70 s runs, the last 60 s
measured; three runs a setting, and medians of the valid runs (the 4-CPU overhead check
compares run 1 with run 1, as planned). Times in ms, from each
request's scheduled time, except the server's own p99.

| Result | Setting | Numbers | What it shows |
|---|---|---|---|
| Query latency by k | 10,000 updates/s, 2,000 queries/s, even arrivals, resolution 9 | p99 / p99.9 / server p99: k = 1: 1.46 / 1.77 / 0.08; k = 5: 1.47 / 1.74 / 0.10; k = 10: 1.47 / 1.82 / 0.13; k = 50: 1.55 / 1.93 / 0.32 | From k = 1 to 50, the p99 rose by 0.09 ms and the server's own p99 from 0.08 to 0.32 ms |
| Resolution | k = 10, rates as above | p99 / server p99: 8: 1.49 / 0.20; 9: 1.47 / 0.13; 10: 1.48 / 0.11 | 9 stays the default: 10 was faster on the server by about one histogram bucket and no faster end to end |
| Update-rate ceiling | 2,000 queries/s at k = 10; the update rate doubled until a step failed | kept up with 1,280,000 updates/s (3 of 3 runs valid, 1,279,987 applied/s); failed at 2,560,000 (1 of 3 valid; the runs sent 98.99%, 96.42% and 99.05% of their schedule) | One process kept up with 128 times the fleet's rate |
| Lock rule | 10,000 updates/s, mutex profile on, with and without 2,000 queries/s | server update p99 with queries 0.40 on 2 and on 4 CPUs, without 1.27 and 1.28; ratio 0.31; every run sent all its updates | Does not trigger on either CPU setting: the single read-write lock stays |
| Profiling overhead | the mutex profile on and off, on 2 and 4 CPUs | no server p99 changed by more than 0.012 ms (the limit was 0.1 ms) | Small, so the profiled lock-rule runs stand for unprofiled ones |
| Queries with and without updates | k = 10, 2,000 queries/s, even arrivals | p50 / p99 / p99.9 / server p99: with 10,000 updates/s 0.71 / 1.47 / 1.82 / 0.13; without 0.64 / 1.39 / 1.60 / 0.05 | Updates added 0.08 ms to the p99, end to end and on the server |
| Poisson against even arrivals | k = 10, 10,000 updates/s, 2,000 queries/s; Poisson seeds 1, 2 and 3 | p50 / p99 / p99.9 / server p99: even 0.71 / 1.47 / 1.82 / 0.13; Poisson 0.62 / 1.48 / 1.89 / 0.14 | Random arrivals moved the p99 by 0.01 ms and the p99.9 by 0.07 ms |

These numbers come from one machine and one process, with no network between the
generator and the server. At this light
load, most of the end-to-end p99 is outside the server (the generator's own lag was
1.12 ms at p99; the likely cause is CPUs waking from idle, not reproduced). Replication,
sharding, the gateway and the network between AZs are not measured yet.

**The update target, stated precisely.** The proposal has two parts:

1. **The outline's rate, unchanged:** the service keeps up with the fleet's 10,000
   updates/s (10,000 vehicles, one update each a second).
2. **New, for headroom:** the index tier keeps up with 100,000 updates/s. In Phase 0 the
   index tier is one `indexd` process; once it is sharded, it is all the index shards
   together, as that phase deploys them.

The outline's target names no path. Updates go from the vehicles through the location
ingester into the index (outline section 3); the gateway takes only queries and
assigns. The AI tool proposes, and I have not decided: part 1 is measured end to end,
through the ingester; part 2 with updates sent straight to the index tier.

"Keeps up with R updates/s" means that each of three runs, none retried, meets all of
these:

- **The load:** R updates/s from 10,000 vehicles (R / 10,000 updates per vehicle a
  second), in batches of 100 (R / 100 calls a second), evenly spaced, at most 256 calls
  in flight, with 2,000 nearest-k queries/s at k = 10 alongside.
- **The run:** 70 s, the first 10 s a warm-up and the last 60 s measured.
- **Valid by the generator's rules:** each stream sent at least 99% of its schedule in
  the measured window, every measured request got an OK reply, and the server refused
  no update as invalid.
- **Added for this target:** the server applied at least 99% of the updates sent in the
  measured window, by its own counter of applied updates
  (`geodispatch_updates_applied_total`), which the generator reads at the start and the
  end of that window. The generator's rules alone would pass a server that answers OK
  but drops updates as older than the vehicle's last `seq`; at 2,560,000 updates/s, run
  1 dropped about a quarter this way.

The outline gives no latency bound for updates, and none is proposed. Measured against
these terms, Phase 0's one process met the generator's rules at 1,280,000 updates/s on 4
CPUs: all three runs were valid. The added rule was not checked run by run then; the
median applied rate was 1,279,987 a second, 99.999% of the rate asked, which shows that
at least two of the three runs met it, not all three.

### The outline's H3 line

The outline said `h3-go` uses cgo. From v4.6.0 it is pure Go (see "Nothing needs cgo" in
"2026-12-20: Phase 0, foundations"), so I had that one line corrected. It is the only
change to the outline.

### Who wrote `internal/assign` and the log

Undecided. Both stay as they are: none of their code changes here (this entry adds one
test to the log's package). The authorship stays recorded as it is, in
[lessons learned](lessons-learned.md#who-did-what).

### Linting both build tags

Kept: `.golangci.yml` lints the files that only the `long` and `faultinject` tags build.

### A rider may hold several active assignments

This is deliberate, and not an invariant. The outline's invariant 1 limits a vehicle to
one active assignment; nothing limits a rider. Assignments are sharded by vehicle, so a
rider's assignments can sit in different shards, and a limit per rider would need those
shards to agree on every assign. Within one shard, retries are covered without it: a
retried request with the same key never makes a second assignment (invariant 3), and a
key reused for another rider is refused. Across shards, a retry is not covered yet: that
is the per-key shard record below. Two different requests from one rider can each get a
vehicle. The state machine already behaves this way, and no code changed; when this was
written no test pinned it, and `TestRiderMayHoldSeveralAssignments` is added in its own
pull request.

### The per-key shard record

When Phase 2 shards the assignment tier, one request trying vehicles in two shards could
succeed in both. How to stop that is decided at the start of Phase 2, with the options
and their trade-offs written down then.

### `ErrNoLog` stays, and "new" is never inferred

The Raft node says that a replica is new explicitly, with a flag or a bootstrap step. It
never takes an empty or missing directory as new: a replica whose disk was lost or
emptied would otherwise start again from an empty log, and could vote twice in one term.

The log already refused this, but no test covered a directory that exists.
`TestEmptyDirectoryIsNotNew` opens, without `Options.Create`, an existing empty
directory, then one holding only the temporary first segment an interrupted first
`Open` leaves, both on the test disk, and an empty directory on a real disk. Each must
give `ErrNoLog` and leave the directory as it was. It fails with either of two faults
planted: an existing empty directory taken as new, and a leftover temporary segment
taken as a log to finish creating (`evidence/2026-12-22/proofs-nolog`, run on a clean
copy of commit `f18ba81`).

### After `ErrUnsafe`: a boot-ID marker, then exit

This replaces "stop serving and wait", written first in "What the Raft node must do with
it" under "2026-12-22: Phase 1, the write-ahead log". I decided the marker, the tmpfs
when the disk write fails, the exit, and a test of each path. Three details below were
added by the AI tool, and I have not decided them: syncing the marker and its directory,
keeping it in a state directory, and removing a marker from an earlier boot. The Raft
node's pull request must:

- on `ErrUnsafe` from any call, write a marker holding the kernel's boot ID
  (`/proc/sys/kernel/random/boot_id`) to its state directory, outside the log's
  directory (where `Open` refuses unknown files), and sync the marker and the directory;
- if that write fails, write the marker to a tmpfs instead, which a restart of the
  machine empties;
- then exit non-zero rather than block;
- at start, before opening the log, look for the marker in both places: while one holds
  the current boot ID, refuse to start and exit non-zero; a marker from an earlier boot
  is removed, and the log opens as usual;
- test each path: the marker written on disk and the exit; a matching marker refusing
  the start; a marker from an earlier boot removed; a failed disk write leaving the
  marker on the tmpfs, which then refuses the start; both writes failing, still exiting
  non-zero.

Points for that pull request to settle (anticipated, not yet encountered):

- a marker that can't be read or parsed: refusing to start is the safe reading;
- if both writes fail, nothing stops a restart in the same boot from opening the log
  again; the node can only say so loudly before it exits;
- a container's own `/run` or `/dev/shm` is emptied when the container restarts, which
  is not enough: the tmpfs must outlive the container but not the machine;
- that a container reads the host's boot ID from `/proc`.

### Also required in the Raft node's pull request

Tests of the five record-level damage cases the log's tests don't yet cover: a short
entry, a snapshot record of the wrong size, a base flag above 1, each framing error, and
logs of several hand-built segments. Each test must be shown to fail with its fault
planted.

## 2026-12-22: the log, changes after a fourth review

Before the Raft node, I had the log's last changes (the third round of review fixes)
and its final state reviewed again, by an AI reviewer that had not seen it before. It
found no blocker, four things to fix and seven nits. An AI tool made the changes below
and ran the checks; I have not reviewed them.

### What changed

- **Every `ErrUnsafe` path is tested.** Two had no test: a failed write or sync that
  can't be cut back, and a failed new segment that can't be removed. Removing either
  `ErrUnsafe` passed every test. `TestFailedCutBackIsUnsafe` now fails each on the test
  disk, which can now fail a truncate or a remove. `TestFailedSyncIsNotTrusted` also
  checks that a failed sync whose cut back works is not `ErrUnsafe`.
- **The docs no longer say to reopen after `ErrUnsafe`.** `Save`'s doc said that after
  any error the replica must reopen the log, and the error every later call returns said
  the same. Both now say not to reopen after `ErrUnsafe`. The doc also said that a
  refused `Save` makes the log refuse later calls; it doesn't, and the doc now says so.
- **`Open` locks the log's directory, until `Close`.** It takes an exclusive `flock` on
  the directory itself, without waiting, before it reads anything, so the log needs no
  lock file. A second `Open`, in this process or another, gets `ErrInUse` and changes
  nothing. Without the lock, a second `Open` on a running log could cut off as torn a
  frame the running log was writing; the running log's next frame would then land at an
  offset its header was not built for, and the next `Open` would drop it, although it
  was acknowledged. The lock is a `flock`, which belongs to the open directory, not to
  the process. A classic POSIX `fcntl` lock belongs to the process: it would let a
  second `Open` in the same process through, and closing any descriptor of the directory
  would drop it. The kernel releases a `flock` when the process ends. `OS.Lock` works
  only on Linux and refuses elsewhere. `TestLogIsLocked` checks the lock on the test
  disk, `TestSecondOpenInTheSameProcessFails` on the real one, and
  `TestLockIsHeldByAnotherProcess` starts the test binary again as a second process that
  holds the log: `Open` here is refused, and once that process is killed, without
  closing anything, `Open` succeeds. Two tests left a log open, and the lock caught
  them; they now close it.
- **The log needs a local file system.** It relies on Linux's rules for syncing files
  and directories, and on `flock`, which Linux emulates on NFS with locks on the server,
  under other rules. The log is not checked on a network file system, and the Raft node
  must keep it on a local disk (on AWS, an EBS volume, not EFS).
- **A seed reproduces a power cut.** The test disk drew its random numbers while going
  through its files in Go's map order, which changes from run to run; it now goes in
  name order. `TestCrashIsReproducible` cuts the power with the same seed 20 times over
  four files with bytes not yet synced, and requires the same bytes each time.
- **Kills are called kills.** Two tests said "the power fails" where the process is
  killed. In the test disk, a call cut short makes every later call fail, so the `Save`
  in those tests returns an error (`ErrUnsafe`, since its cut back fails too) that
  stands for a process that died and returned nothing. Their comments now say so.
- **Replay's snapshot rules.** Three hand-built cases: a snapshot at index 0, one at the
  same index with another term, and one that disagrees with a committed entry. Replay
  checks record by record, so it does not check the order of the entries inside one
  frame; any log it accepts is one that a series of one-entry `Save` calls could have
  written. The test's comment no longer claims more.
- **Comments.** The package comment no longer says a dropped last frame "was never
  acknowledged" as a fact (see the limits below). The comment on frames no longer says
  a stale block can't pass for a frame. The `ErrUnsafe` doc names its three paths. A
  failed new segment is now closed before it is removed, as some systems can't remove an
  open file (no test: the tests run on Linux, which can).

### Limits found

- **A kill between a failed sync and the cut back.** The process dies before it can
  return `ErrUnsafe`, so no marker is written. The restarted process reads the log
  through the page cache, where the bytes the failed sync did not write still are,
  marked as written; `Open`'s own sync may then report success, so it returns them as
  durable although the disk does not hold them. The boot-ID marker the Raft node writes
  (see "2026-12-22: my answers to the open questions") can't cover this window. A
  possible later fix: `Open` reads the log with `O_DIRECT`, which reads from the disk
  rather than the page cache, so the unwritten bytes would look like a torn write and be
  dropped. Not built or measured: `O_DIRECT` needs aligned buffers, reading the whole
  log uncached costs time at start, and some file systems (tmpfs among them) refuse it
  (anticipated, not yet encountered).
- **Segment numbers are used again.** After a failed `Compact` or a failed new segment,
  the next segment takes the same number. A stale block of the earlier file, at a
  matching offset, would then pass for a frame. That needs a file system that shows a
  file's old blocks after a crash; ext4 in its default mode and xfs are documented not
  to do this. A random number per file in the header would close it; not done.
- **The last frame.** Damage to the last frame of the last segment is still dropped as
  a torn write, as "The limits of that rule" above says.

### How it is checked

14 planted faults, each run on a clean copy of commit `025a2cf`, and each caught by its
test (my evidence folder, `evidence/2026-12-22/proofs-wal-review4`):

- either `ErrUnsafe` removed;
- the error after `ErrUnsafe` advising a reopen;
- `ErrUnsafe` returned when the cut back works;
- the lock released at once, not released by `Close`, or not taken on disk;
- each of the three snapshot rules skipped on replay;
- the test disk back in map order;
- and three of the tests' own guards, each shown to fire:
  - the create test's loop stopped at 10 calls;
  - the compaction test with one frame per base segment;
  - the inner frame moved by one byte.

Three more faults, for the lock tests, in four runs on a clean copy of commit `85e5f7e`,
each caught (`evidence/2026-12-22/proofs-wal-lock`): no `flock` taken (run against the
same-process test and against the other-process test); a shared lock instead of an
exclusive one; and a lock that `Close` does not release.

The pull request's own review then found only nits, and these changed: `Close` keeps an
earlier error, so `ErrUnsafe` stays the answer after it; the advice not to reopen is
checked by its words, the one check that reads them; the tests that are killed in a
`Save` check that it returned `ErrUnsafe`; a snapshot of term 0 is refused on replay;
a killed process's Log, closed late, must not release the new holder's lock; a Log whose
write failed must still release its lock at `Close`; `Open`'s doc says to close a Log
before opening it again; and the lock's comment says what to expect on NFS.

Two of the snapshot faults (index 0, and the same index with another term) were caught
only through the message: with the rule skipped, another rule still refused the log.
The whole package's tests pass with the race detector, and lint finds nothing.

## 2026-12-22: the log, one error for each rule

I asked for each rule the log keeps to have its own error, and for the tests to
check errors with `errors.Is`, not the error's words. An AI tool made the change, and
also wrote the five record-level damage tests ahead of the Raft node, since they check
the same errors.

### What changed

- `errors.go` holds one unexported error for each rule: 37 of them, for the files in
  the directory, frames and records, the hard state, entries, snapshots, and a closed
  log. They stay unexported, so callers still see only `ErrCorrupt`, `ErrNoLog`,
  `ErrUnsafe` and `ErrInUse`; the Raft node stops on any of them and needs no more.
- Damage that `Open` finds wraps both `ErrCorrupt` and the rule's error. A `Save` or
  `SaveSnapshot` that the checks refuse returns the rule's error alone, as before.
- The replay check of a segment's header is split in two: a header naming another
  segment, and a header that is not valid.
- The tests check each refusal with `errors.Is` against the rule's error. The only check
  left that reads an error's words is the advice after `ErrUnsafe` not to reopen the log
  before the machine restarts, since those words are what the error is for.

### The five damage tests

These were required of the Raft node's pull request; they are here instead, since they
check the log alone:

- a short entry, a snapshot record of the wrong size, and a base flag above 1, each
  refused on replay;
- each framing error: a record header cut short inside a valid frame, a record that runs
  past its frame, and a frame of length 0. A frame of length 0 never passes the frame
  check, so it is refused as a damaged frame with a valid one after it; the error for a
  frame without records can't be reached from a segment, and the test says so;
- logs of several hand-built segments (`TestHandBuiltSegments`). Refused: a gap between
  segments, a header naming another segment, an empty segment before the last, a term
  that goes back, a gap in the entries, and a commit index that goes back across
  segments. Accepted: two good segments, and a newer base segment with the old one
  removed.

### How it is checked

Moving from words to errors must not weaken any check, so every planted fault of the
log was run again on a clean copy of commit `efbe020`:

- `evidence/2026-12-22/proofs-pr12`: 58 runs, all caught, none failing to build. They
  are the 48 faults of the log's own pull request, three of which run against two tests
  each (their own, and the crash test), so 51 runs; the five new damage faults, each
  rule's check removed; the fuzz run; and the CI crash step.
- `evidence/2026-12-22/proofs-r4-on-sentinels`: 22 runs, 21 caught. They are the 14 of
  the fourth review, the 4 runs of the lock's 3 faults (one fault run against two
  tests), and the 4 from the review of pull request 10.

The run not caught is `os-no-flock` against `TestLogIsLocked`. It is not a gap. That
fault removes the real `flock`. When the fourth review's faults were run, on `025a2cf`,
`TestLogIsLocked` had a part on a real disk, and that part caught it. Commit `85e5f7e`
then moved that part, with the same check, into `TestSecondOpenInTheSameProcessFails`.
The fault list kept the old test name. In the same run, the same fault was caught by
the two tests that now use the real lock (`os-no-flock-same-process` and
`os-no-flock-other-process`).

This pull request's first review found no blockers. It had two should-fix findings:

- four refusals were still checked only for an error. A committed entry changed, a
  snapshot against a commit, and two snapshots that go back now each check the rule's
  error, and that the error is not `ErrCorrupt`;
- the run counts above, which I had given without their breakdown.

Its nits, all fixed:

- the newer-base good case now holds, in the older segment, a commit index that replay
  would refuse, so it passes only if replay starts at the newer base;
- `TestDamageIsRefused` checks that the error names the file to look at: an unknown
  file, the snapshot, or the damaged or missing segment;
- a new test reaches the two errors no test reached: a frame without records
  (`records` of an empty body) and a call after `Close`;
- the record helpers have longer names;
- a doc comment is back on its test;
- one rule error had a "wal:" prefix the others lack, and no longer has it. `errClosed`
  keeps it, since a caller gets it on its own, not inside another error.

Seven faults for these new checks were each caught on a clean copy of `5ccdaec`
(`evidence/2026-12-22/proofs-pr12-review`). Three of them showed that the four checks
still printed their old messages ("was accepted", or "was changed") when another rule
had refused the call. They now print the error, and the seven were caught again on
`550c0c2` (`proofs-pr12-review-b`).

A second review, of those fixes, found no blockers and two should-fix findings, both
fixed: the error for a missing snapshot did not name the snapshot's file, and only five
of the damage cases checked that the error names a file. Now every case states the file
its error must name, except snapshots with no segment, where no one file is to blame.
Its nits are fixed too: the unknown-file error has a colon before the name,
`SaveSnapshot` and `Compact` after `Close` are checked like `Save`, and the wording
above. Five faults for these checks were each caught on a clean copy of `d70784a`
(`evidence/2026-12-22/proofs-pr12-review2`): the name removed from the missing-segment,
missing-snapshot and empty-segment errors; `Compact` working after `Close`; and
`SaveSnapshot` after `Close` wrapped in `ErrCorrupt`.

A third review, of those fixes, found no blockers and one should-fix: three of the
new name checks (an older segment cut short, a byte flipped mid-segment, a huge frame
length) went through an error that no fault had taken the name out of. With the
segment's name removed from that error, on a clean copy of `675bfb9`, four damage cases
fail
(`evidence/2026-12-22/proofs-pr12-review3b`; the first try, `proofs-pr12-review3`,
planted nothing because the fault was missing from my list, and its README says so).
Its two nits are answered, not changed: the colon in the unknown-file error is wording,
which the tests leave alone; and the error for snapshots with no segment names no file
because no one file is at fault, so it is left as it is.

The whole package's tests pass with the race detector, and lint finds nothing.

## 2026-12-22: the Raft node, part 1: the boot-ID marker

The first part of the Raft node keeps the log closed after `ErrUnsafe` until the machine
restarts, as I decided in "After `ErrUnsafe`: a boot-ID marker, then exit". An AI tool
wrote it (`internal/raftnode/bootmark`), and I have not reviewed it.

### How it works

- `Marker.Check(bootID)` runs at start, before the log is opened:
  - it takes an exclusive lock on a file in the state directory, which the replica
    keeps until it exits, so no second process reads or removes this replica's
    markers while a replica that may still write one is alive;
  - it refuses the start if the tmpfs directory is not on a tmpfs or ramfs
    (`ErrNotTmpfs`), since a marker there would outlive the machine or die with the
    container;
  - it reads every marker (on the tmpfs, on disk, and a temporary disk file an
    interrupted write left) before it removes any;
  - a marker of this boot refuses the start (`ErrSameBoot`);
  - a marker that can't be read, isn't a regular file, or makes no sense refuses it
    too (`ErrUnreadable`), and the error names the file. A temporary disk file is
    named with its boot: one of this boot refuses the start whatever it holds, and
    one of an earlier boot is removed;
  - markers from earlier boots are removed, and the directory synced; a removal or
    sync that fails refuses the start.
- `Marker.Exit(bootID, cause, w)` is what the replica does on `ErrUnsafe`. It writes the
  marker, says what happened, and returns a non-zero status for the process to exit
  with. When no marker could be written anywhere, it says loudly that nothing stops a
  restart in this boot from opening the log.
- `Marker.Write(bootID)` writes the marker to two places:
  - the tmpfs directory first, with no sync, so a process killed while writing the
    disk copy has already left one;
  - then the state directory on disk: a temporary file, synced, renamed into place,
    and the directory synced. A failed attempt keeps what it left.
- `BootID` reads `/proc/sys/kernel/random/boot_id` and checks that it is a UUID.
- The process that calls `Check` at start and `Exit` on `ErrUnsafe` is `cmd/assignd`,
  in a later part. Until then nothing calls them, so the log is not yet guarded.

### Decisions the AI tool made, for me to confirm

- **Both places, not "the tmpfs if the disk fails".** I decided the tmpfs as the
  fallback when the disk write fails. The marker now goes to both, tmpfs first. This
  is a superset of my rule. The tmpfs copy holds when the disk is failing, and it
  holds against a kill during the disk write. The disk copy holds if the tmpfs was
  lost with the container.
- **The disk copy is synced, file and directory.** This was one of the three details I
  had not decided. The first version did not sync, on the reasoning that the page
  cache holds the marker within the boot. Its review showed that reasoning was wrong:
  after a writeback error, Linux marks the pages clean, so they can be evicted, and an
  unsynced marker could vanish within the same boot. A sync that fails counts as a
  failed write.
- **The marker is in the state directory**, which is outside the log's directory, as
  decided.
- **A marker from an earlier boot is removed**, as proposed, after every marker has
  been read.
- **A marker that can't be read refuses the start.** That is the safe reading the notes
  anticipated, and it needs an operator after a restart. The disk write goes through a
  temporary file and a rename, so a power cut during it does not leave a broken marker
  that would refuse every start after the restart.
- **The state directory is locked from the check until the process exits.** A replica
  that starts while another on the same directory is still alive could otherwise remove
  the marker the other is about to write.

### Still to settle (anticipated, not yet encountered)

- A container sees the host's boot ID in `/proc`, because that file is not namespaced.
  Sandboxed runtimes (gVisor, Kata) give each sandbox its own kernel and boot ID, while
  the host's page cache outlives it. This is to be checked when the replicas run in
  containers (Phase 6).
- The tmpfs must outlive the container but not the machine. In Kubernetes that means a
  directory on the host's `/run`, mounted into the pod. The check refuses a directory
  that isn't a tmpfs, but it can't tell the host's tmpfs from one private to the
  container.

### How it is checked

19 tests on a real disk (a temporary directory) and the machine's tmpfs (`/dev/shm`),
with a wrapper that makes chosen calls fail. A failed write in that wrapper leaves half
the data in the file, as a real one may. They cover:

- the marker written to both places, refusing the same boot, and still refusing when
  the tmpfs copy is gone;
- markers from an earlier boot removed, with or without a leftover temporary file;
- a disk write failing (at the directory, the write, the sync, the rename, or the
  directory sync): the start is refused by the temporary file the write left, if any,
  and without it by the tmpfs copy; after a restart nothing left on disk refuses it;
- a tmpfs write failing, or a tmpfs directory not on a tmpfs: the disk copy refuses
  the start;
- both writes failing (`ErrNotWritten`, naming both places);
- seven kinds of unreadable marker in each place, a failed read, a directory, a
  dangling link, and a state directory that is a file, each refusing the start;
- this boot's marker anywhere refusing the start before any earlier marker is removed;
- a failed removal, or its failed sync, refusing the start;
- the state directory's lock, and its release when a check refuses;
- `ErrNotTmpfs`, and the tmpfs test on `/dev/shm` and on the source directory;
- bad boot IDs and directories refused;
- the boot ID read from the kernel;
- `Exit` in a child process: a non-zero exit status, what it says, and the next start
  refused (or, when nothing could be written, the warning).

The first version had 16 planted faults, each caught
(`evidence/2026-12-22/proofs-bootmark` and `proofs-bootmark-b`). The reworked version
has 26, each caught on a clean copy of `d6be350` (`proofs-bootmark2`, and
`proofs-bootmark2b` for one whose first planting did not build). Among them: the tmpfs
copy not written, the disk copy not written, not synced, or its directory not synced;
the lock not taken, or kept after a refused check; links followed; this boot's
temporary file not looked at; a marker removed before the refusal; the exit status 0;
and the tmpfs test always saying yes.

### After the second review

A second review, of the reworked version, found no blockers and five should-fix
findings, all fixed:

- **Replicas sharing the tmpfs directory.** Three replicas on one machine, or pods
  sharing the host's `/run`, would have shared one marker there: one replica's failure
  would have refused every replica's start. Each replica now has an ID, and its tmpfs
  marker is named with it.
- **Two writes at once.** Two calls that both got `ErrUnsafe` could write the same
  temporary file at once, and leave a cut-short marker behind. Writes in one process now
  take turns.
- **The lock and the garbage collector.** An unreachable open file may be closed by the
  garbage collector, which would release the lock without a sign. `Check`'s doc says the
  caller must keep the lock until it exits.
- **A cut-short temporary file of this boot.** It was passed over, on the reasoning that
  the tmpfs copy decides; but that copy may be the one lost with the container. The
  temporary file is now named with its boot ID, and one of this boot refuses the start,
  whole or not. One of an earlier boot is removed.
- **A failed rename.** It removed a temporary file that was whole and synced; it now
  keeps it, as a marker of this boot.

Its nits, also fixed: the write does not follow a symbolic link; a tmpfs directory
inside the state directory, or the other way round, is refused; the boot ID is
read once, at start; the exit test checks that both copies were left; and the
state-directory test checks where the refusal came from. One nit is answered, not
changed: the tmpfs test uses the source directory as a directory that is not a tmpfs,
which holds in CI and in WSL.

Three tests were added (replicas sharing the tmpfs, writes that do not overlap, a write
that does not follow a link), and one case: this boot's temporary file, whole, cut
short, or empty, refusing the start.

32 planted faults, each caught on a clean copy of `fde47cd`
(`evidence/2026-12-22/proofs-bootmark3`, and `proofs-bootmark3b` for one whose first
planting did not build). They are the 26 earlier ones, with two dropped whose code is
gone and one merged into a stricter one, plus the new ones: a shared tmpfs name, writes
that overlap, a temporary file not named with its boot or of this boot passed over, an
earlier one kept, a failed rename removing its file, links followed, nested directories
accepted, and any replica ID accepted.

### After the third review

A third review found no blockers and four should-fix findings, all fixed (the second
bullet holds two):

- a failed disk write removed its temporary file, which `Check` would have taken as a
  marker of this boot, whatever it held; a failed attempt now keeps what it left;
- the notes said a cut-short temporary file was not refused, and that a failed attempt
  removed what it left; both are corrected above;
- `Exit` said a copy kept the log closed when nothing had been written, because the
  replica or boot ID was not valid; that case is now `ErrNotWritten`, with the warning.

Its nits: both directories must be absolute paths; the lock file is opened without
following a link, with a test; the test file builds on Linux only, where its
`/dev/shm` and `/proc` are; the replica ID's doc says it must be unique among the
replicas sharing the tmpfs, shard included; a test checks that an earlier boot's
tmpfs marker is removed; and the doc names the case of a temporary file that can't be
removed, which refuses every start until an operator removes it. Two are answered,
not changed: `Exit` has no deadline, as a process stuck in a disk sync can't be
stopped from inside it, and the tmpfs copy is written before the disk one (the doc
now says so); and in the failed-disk-write test the refusal may come from the disk's
leftovers as well as the tmpfs copy, which the test's comment now says (after the
fourth review, the test checks each separately).

36 planted faults, each caught on a clean copy of `f4242a9`
(`evidence/2026-12-22/proofs-bootmark4`): the 32 of `proofs-bootmark3`, less the one
that expected a failed write to remove its file, plus a failed write removing it, an
invalid ID not reported as nothing written, relative directories accepted, the lock
taken through a link, and an earlier boot's tmpfs marker kept.

### After the fourth and fifth reviews

A fourth review, of the changes above alone, found no blockers, two should-fix
findings and five nits, all fixed:

- the failed-disk-write test now removes the temporary file after the first refused
  start, and checks that the tmpfs copy alone refuses the next one, naming it;
- a relative tmpfs directory is a bad-config case, and each case must come back as
  `ErrNotWritten` from `Write`, relative ones saying "absolute";
- the lock-link test checks for `ELOOP`; `Exit`'s warning is tested with a relative
  directory too; the docs say `Lock` refuses a link; a count in these notes is fixed.

A link at the lock file refuses every start, after a restart too, until an operator
removes it; the error now says so, and `Check`'s doc names the case. A fifth review, of
those fixes, found no blockers and two should-fix findings, both fixed: the
relative-directory tests now run in a directory of their own (a planted fault had left
directories in the package's directory), and this section records the reviews. Its
nits are fixed too: the first refusal after a failed disk write must name the temporary
file when one was left; the lock's errors are all wrapped, with the name given once;
and `Check`'s doc names the lock-link case. A sixth review, of those fixes, found no
blockers and no should-fix findings; its nits are fixed here. Not tested: a lock
failure other than the lock being held, which the real file system can't be made to
give.

40 planted faults, each caught on a clean copy of `3d37bff`
(`evidence/2026-12-22/proofs-bootmark5`): the 36 above, plus the tmpfs marker not read,
a relative tmpfs directory accepted (in the bad-config test and in `Exit`'s), and the
lock link's error not saying what to do. On the final commit, the same 40 and a 41st,
this boot's temporary file not read first (`proofs-bootmark7`).

## 2026-12-22: the Raft node, part 2: the log as etcd Raft's storage

The second part of the Raft node runs etcd Raft (`go.etcd.io/raft/v3`, v3.7.0) on the
replica's write-ahead log. An AI tool wrote it (`internal/raftnode/storage.go`), and I
have not reviewed it.

### How it works

- `OpenStorage(fs, dir, isNew)` opens the log and loads it into a `raft.MemoryStorage`,
  which is what Raft reads:
  - the log is created only when `isNew` says the replica is joining for the first
    time. A replica that is not new and has no log gets `ErrNoLog`: its disk was lost or
    emptied, and it must be replaced, not restarted as new. A replica started as new
    whose log holds state gets `ErrNotNew`;
  - every other error from the log (`wal.ErrCorrupt`, `wal.ErrInUse`,
    `wal.ErrUnsafe`) is returned as it is, and the replica stops.
- `Persist(ready)` runs before the Ready's messages are sent. It saves the leader's
  snapshot first, then the hard state and the entries, and only then updates the memory
  Raft reads. If the log fails, the memory is left as it was, and the replica must stop.
  - Entries that one write can't hold (the log's frames are at most 256 MiB) are saved
    by the log's new `SaveAll` in several writes, each synced, with the hard state in
    the last. A crash between two leaves entries without the vote or commit that came
    with them, which Raft accepts: entries received, not yet acknowledged.
  - `Storage` offers only Raft's reads, `Persist` and `Close`: the memory is not
    exposed, so nothing can change it without the log.
- The snapshot the log keeps is the whole Raft snapshot, encoded: its index and term,
  the cluster's configuration (`ConfState`), and the state machine's data. A restart
  recovers the configuration with it, and refuses (`wal.ErrCorrupt`) a snapshot whose
  own index and term are not the ones the log names.
- Each entry's Raft type is kept, so configuration changes replay as configuration
  changes after a restart.

### Decisions the AI tool made, for me to confirm

- **etcd Raft v3.7.0**, the latest release. It uses the current protobuf API (pointer
  fields), so the tests compare entries by value, as Raft reads them, not by which
  fields were set.
- **Memory after disk.** Persist changes nothing Raft can read until the log has it.
- **`ErrNotNew`**, a refusal I added beside the decided `ErrNoLog` rule: a replica that
  has run before must not be bootstrapped again by being started as new.

### How it is checked

- `TestReplicasRestartFromTheirLogs`: three replicas of etcd Raft on real logs, in one
  process, for 12 seeds. Each run has 600 steps with 15% of messages dropped, messages
  reordered, commands proposed and replicas restarted at random, then 300 quiet steps.
  - After every restart, what the replica reads back must equal, exactly, a plain
    `MemoryStorage` that was given the same Readies: hard state, configuration,
    snapshot, and every entry.
  - At the end, all replicas must have applied the same commands in the same order.
  - In one run, each seed made 19 to 33 restarts and committed 22 to 48 commands. The
    counts vary between runs of the same seed: etcd Raft draws its election timeouts
    from its own source, which a test can't seed. So a failure can't be replayed from
    its seed, and each planted fault is run three times.
  - What this test does not reach: no snapshot and no configuration change beyond the
    first ones happen in it, and a follower's tail is overwritten rarely (twice in the
    12 seeds of one run). The tests below cover those cases one by one.
- `TestLeadersSnapshotSurvivesARestart`: a follower installing a leader's snapshot
  with a configuration, with entries after it (one of them a configuration change),
  then a newer snapshot past the log's end. It is checked in memory and after each
  restart.
- `TestANewReplicaIsSaidSoExplicitly`: no log, an empty directory, a log with state
  started as new, and a new replica whose first start saved nothing.
- `TestLogErrorsStopTheReplica`: `wal.ErrInUse`, `wal.ErrCorrupt`, and a snapshot naming
  another position, which is refused twice in a row (so the refusal released the log).
- `TestFailedPersistLeavesMemoryAsItWas`: syncs that fail, each on a fresh log: the
  entries', the snapshot's, and the entries' after a snapshot that was saved. None of
  them reaches the memory Raft reads, and the error is the failed sync, not
  `wal.ErrUnsafe`: the log could undo what failed (it cut a segment's failed bytes off;
  a snapshot's temporary file Open removes), so a restart of the process may reopen it.
- `TestOverwrittenTailIsReplaced`: entries 1 to 5 in term 1, then 3 and 4 in term 2,
  as a new leader sends them; checked in memory and after a restart.
- `TestPersistSplitsWhatOneWriteCannotHold`, and in the log `TestSaveAllSplits...` and
  `TestSaveAllCutShortLeavesAPrefix`: with the frame limit lowered for the test, 20
  entries are saved in several writes and read back; a crash or kill at each call
  leaves the old hard state with the first entries, or everything. In
  `TestSaveAllCutShortLeavesAPrefix` the new hard state is a new term and vote, with a
  commit the first batch holds, so the log's own checks don't hide one saved too early.
- `TestSaveAllRefusesAsAWhole`: a `SaveAll` refused for a commit past the end, entries
  out of order in a later batch, or an entry too big in a later batch returns that
  error, changes no file, and the log takes the next call.
- `TestSaveAllFitsTheLimitExactly`: every frame limit from 200 to 400 bytes with entries
  of 0 to 40 bytes and a hard state; no batch is too big, every batch but the last is
  as full as it can be, and some fill the limit to the byte (86 frames).

12 planted faults, each caught on a clean copy of `695a865`
(`evidence/2026-12-22/proofs-pr14`):

- the snapshot saved after the entries;
- the configuration dropped from the snapshot;
- the entry type dropped;
- the hard state or the entries not saved;
- the memory updated before the disk;
- the memory's entries or hard state not updated;
- "new" inferred from a missing log;
- a log with state accepted as new;
- a refused open keeping the log locked;
- a snapshot at another position accepted.

### After the first review

An independent review found no blockers, four should-fix findings and four nits, all
fixed:

- the cluster test reached less than these notes said (no snapshots, two overwritten
  tails), so the claim is narrowed and the cases have their own tests;
- its counts are not reproducible from the seed, as said above;
- a Ready's entries were saved in one write, which the log refuses over 256 MiB; they
  are now split, and a proposal over 64 MiB (`wal.MaxEntryData`) is to be refused by
  the node before it reaches Raft;
- the memory Raft reads was exposed, so a caller could change it without the log;
- the failure cases share no log, assert the error, and include a snapshot saved
  before the entries fail.

### After the second review

A second review, of those fixes, found no blockers, three should-fix findings and four
nits, all fixed or answered:

- a `SaveAll` that the checks refused in a later batch left the first batches saved,
  and the log open; it now checks everything before its first write, and a later write
  that fails all the same makes the log refuse every call after it;
- the crash test could not see a hard state saved too early, since the log's own
  commit check refused it first; its new hard state is now one the log would accept;
- nothing tested the size arithmetic at the limit; the sweep above does;
- the notes are corrected (the snapshot's failure is not a cut), the reserved room for
  the hard state is commented, and the 64 MiB refusal is in "Not yet".

### After the third review

A third review, of those fixes, found no blockers, one should-fix finding and three
nits, all fixed:

- an entry too big for a lowered frame limit was refused only when its batch was
  built, after earlier batches were saved; every entry's size is now checked first;
- with that, a later batch can fail only to write, which already makes the log refuse
  further calls, so the second guard I had added could not be reached, and no test
  could show it working; it is gone, and the doc says why;
- the refusal test names the error each case must give and checks that no file
  changed; the sweep checks that every batch but the last is full; a test is named.

A fourth review, of those fixes, found no blockers, one should-fix finding and two
nits. Its should-fix: nothing tested the size check at its edge, so three wrong
versions of it (without the room for the hard state, with `>=`, and with one byte
less room) passed. `TestSaveAllSizeCheckAtTheEdge` now saves a last entry of 246 bytes
at a 300-byte limit and refuses one of 247. Its nits: the sweep takes the hard state's
size from its encoding, and the doc says the size check keeps room for a hard state
(also when there is none: a few bytes, refused only within 29 bytes of the limit).

27 planted faults, each run three times on a clean copy of the final commit
(`evidence/2026-12-22/proofs-pr14f`): the 12 of `proofs-pr14`, plus Persist in one
write, an overwritten tail not saved, the snapshot in memory before the entries are
saved, and in `SaveAll` the hard state saved first (two tests), no split, the frame
limit ignored, the checks skipped, no room for the hard state, the entry header
counted short, the size not checked first, batches cut short, and the size check
without the room for the hard state, with `>=`, and one byte short.

### Not yet

The node loop is not here yet: ticking, sending messages, applying committed commands to
the state machine, proposing and waiting. Nor are the transport, taking snapshots and
compacting. Those are the next parts. A proposal over the log's 64 MiB entry limit
(`wal.MaxEntryData`) must be refused by the node before it reaches Raft: until then,
such an entry would stop the replica at every restart. The boot-ID marker that keeps
the log closed after `wal.ErrUnsafe` is a separate part (part 1); the process that uses
it comes with `cmd/assignd`.

## 2026-12-22: the Raft node, part 3: the replica's loop, and a transport with faults

The third part of the Raft node runs a replica: Raft's loop, the state machine, and
proposals with their results. It also adds an in-process network and a transport that
loses, delays and cuts off messages, for the tests now and the failure test later. An
AI tool wrote it (`internal/raftnode/node.go`, `transport.go`), and I have not reviewed
it.

### How it works

- `Start(cfg)` checks the configuration (the replica is one of `Peers`, no peer is 0
  or given twice, the log and state directories are absolute and neither is inside the
  other; `ErrBadConfig` otherwise). A new replica then compares its timing rules with
  any recorded (`ErrOtherRules`), opens its log (creating it only if no rules are
  recorded; `ErrNotNew` if it holds state), and only then records its rules. Recorded rules therefore mean the log was
  made before them, so a new start that finds rules but no log is a replica whose log
  is lost: it gets `ErrNoLog`, as a start that is not new does, and must be replaced.
  A replica that has lost its log and its rules file both (one volume replaced, say)
  can't tell that it ran before: only the operator keeps it from being started as new
  under its old ID.
  A replica that is not new opens its log (so a lost log gets `ErrNoLog`) and then
  checks its rules. A new replica bootstraps the group from `Peers`.
- One goroutine owns Raft and the state machine. Each Ready is handled in this order:
  it is made durable (`Persist`), then its messages are sent, then its committed
  entries are applied, then the waiting proposals end if the leader or the term
  changed, then Raft is told (`Advance`).
- Every replica applies the command decoded from the committed entry, the proposer
  included, never the one it holds in memory. An entry that does not decode, or that
  the state machine refuses for its position, stops the replica (`ErrBadEntry`): it
  must not skip an entry the others apply.
- Any error from the log stops the replica, and `Err()` says why. For `wal.ErrUnsafe`
  the process must then exit through the boot-ID marker; that is `cmd/assignd`'s part.
- `Propose(ctx, cmd)` dates the command with the replica's clock, proposes it, and waits
  for the result of applying it here. A follower's proposal goes to the leader. The
  wait ends with the result, with ctx, after `ProposeTimeout` (10 s) if ctx has no
  deadline, or with `ErrOutcomeUnknown` when the leader or the term changes. In those
  last three cases the command may still be applied later, or never: the caller
  retries with the same idempotency key, and gets the first result if there was one.
  While there is no leader, Raft refuses it (`ErrDropped`), and nothing was proposed.
- A Ready that carries a snapshot stops the replica with `ErrSnapshot`, before the
  snapshot is made durable. Installing snapshots comes with snapshots themselves.
- The leader proposes an Expire command every `ExpireEvery`, so leases end on time.
- `MemNet` delivers messages between replicas in one process; `Faults` wraps any
  transport and loses messages at a rate, delays them by a random time (so they arrive
  out of order), cuts links between groups of replicas, both ways, and cuts one link in
  one direction (`Cut`).

### Decisions the AI tool made, for me to confirm

- **The state machine's index counts commands, not Raft entries.** The state machine
  needs consecutive indices, and Raft's log also holds a new leader's empty entry and
  configuration changes. Every replica skips the same entries, so the count is the
  same everywhere. Snapshots (a later part) must store it with the Raft index.
- **A proposal's entry carries the proposer's ID, a random number drawn at each start,
  and a sequence number**, before the encoded command. The proposer answers a waiting
  caller only from an entry with all three; without the random number, an entry
  replayed after a restart could answer a new proposal with an old result.
- **The timing rules are recorded at creation** (`assign-rules.json` in the state
  directory, written synced), and a replica started with other rules is refused
  (`ErrOtherRules`): replaying the log with another lease would make it diverge.
- **A proposal over the log's entry limit is refused** before it reaches Raft
  (`ErrTooBig`), since the log would refuse it at every restart.
- **Proposals whose callers stopped waiting are dropped** from the waiting list on the
  Expire cadence, so the list does not grow.
- **Raft's settings:** a tick of `Tick`, elections after 10 ticks, a heartbeat each
  tick, `CheckQuorum` and `PreVote` on (a leader cut off from the majority steps down,
  and a replica that rejoins does not disrupt the term).
- **A proposal waits at most `ProposeTimeout`, 10 s by default,** when its caller gave
  no deadline. A follower's forwarded proposal that is lost is never sent again, and
  without a bound the caller would wait for ever.
- **A change of leader or term ends every waiting proposal with `ErrOutcomeUnknown`**,
  after the Ready's committed commands have answered theirs. Some of them may still
  commit under the new leader; the caller's retry with the same key finds out.
- **A snapshot is refused (`ErrSnapshot`) until this code can install one**, rather
  than saved and ignored, which would let the replica apply later commands to a state
  machine without the snapshot's state.
- **The upgrade rule for the timing rules:** the file must hold exactly the JSON the
  replica's rules encode to, byte for byte. A later version that adds a field to the
  rules must handle an older file explicitly; until then any difference refuses the
  start.

### How it is checked

Three replicas in one process, on real logs in temporary directories, with a tick of
10 ms. Each test stops every replica it started.

- `TestReplicasAgree`: 40 updates through all three replicas, followers included; the
  state machines are byte for byte the same at the end, and pass their own check.
- `TestReplicasAgreeOverABadNetwork`: 30 updates with 20% of messages lost and delays
  of up to 30 ms, retried when their outcome is unknown; all applied, the same
  everywhere.
- `TestAcknowledgedResultsSurviveLeaderLoss`: the leader is stopped after 10
  acknowledged updates; 10 more go through the new leader; the old one restarts from
  its log, catches up, and every acknowledged update is on every replica.
- `TestRestartedReplicaCatchesUp`: a follower misses 15 updates and catches up.
- `TestMinorityCannotCommit`: a leader cut off from the others can't get a proposal
  acknowledged, the majority goes on, and after the network heals the cut-off command
  is applied nowhere.
- `TestMessagesFollowTheLog`: a transport checks, as each message leaves, that the
  sender's log already holds the entries it acknowledges and the vote it grants.
- `TestBadEntryStopsTheReplicas`: an entry shorter than the envelope, and one that is
  not a command, stop every replica after the commands before them.
- `TestFailedSyncStopsTheReplica`: a follower whose syncs fail stops, says why, and
  refuses proposals; the other two go on.
- `TestStartRefusals`: other timing rules, a start as new again, a lost log (absent,
  or an empty directory, as new and not), a rules file missing from a replica that is
  not new, a second start and a second copy while the replica runs, and eight bad
  configurations (not a peer, a peer twice, peer 0, relative directories, one
  directory inside the other, the same directory). Each refused new start leaves the
  log's files as they were.
- `TestAcknowledgedCommandsSurviveAPowerCut`: three callers propose updates; after 60
  are acknowledged, the power goes off on all three replicas at once, just after a
  write and before its sync. Each file then loses what was written after its last
  sync, and a file whose directory entry was never synced disappears. All three restart
  from their logs, and every acknowledged update is on every replica. The test fails if
  the cut lost no bytes. (The file system model counts renames, removals and
  truncations as durable at once, and keeps directories; it is in `power_test.go`.)
- `TestCutOffLeaderStepsDown`: a leader cut off from the others steps down, and the
  proposal waiting on it (with a 10 s deadline) gets `ErrOutcomeUnknown` within 3 s.
  Retried through the new leader, it is applied; a first retry that finds it applied
  already (`STALE_SEQ`) fails the test.
- `TestCutShortNewStartCanBeRedone`: a new replica's first start, cut short after its
  log is created and closed but before Raft's first state reaches it, with or without
  its rules recorded, starts again as new and leads; a new start refused for other
  rules leaves no log behind. A crash inside the log's creation is the log's own
  tests' concern.
- `TestRejoiningReplicaKeepsTheTerm`: a follower cut off for 1 s (five to ten election
  timeouts) comes back without changing the term or the leader.
- `TestProposeTimeoutBoundsAWait`: a follower's proposal with no deadline, forwarded
  over a link that loses it, ends with the deadline after `ProposeTimeout`.
- `TestSnapshotIsRefused`: a snapshot sent to a follower stops it with `ErrSnapshot`,
  and the snapshot is not in its log.
- `TestExpireEndsLeases`: an assignment not renewed is expired on every replica.
- `TestAbandonedProposalsAreForgotten`: a follower's proposals, lost on the way to the
  leader and abandoned by their callers, are dropped by the next sweep while the leader
  stays the same.
- `TestOldEntryAnswersNoNewProposal`, `TestTooBigIsRefused`, `TestFaults`: the rules
  above, one by one.
- Every acknowledged update's result must be about the vehicle it updated, in the
  cluster helpers and in the power-cut test.

The package passes three runs in a row with the race detector (37 s on 1f9b9b7; the
test command, building included, peaked at 234 MB).

### Planted faults

32 faults, each planted alone in a clean clone of 1f9b9b7, with the test named for
it run three times: 32 of 32 caught. Two of them crash the test binary through etcd
Raft's own panic rather than fail an assertion: ignoring an error from `Persist`
("tocommit(6) is out of range"), and installing a snapshot instead of refusing it
("need non-empty snapshot"). The evidence and the list are in
`evidence/2026-12-22/proofs-node9`.

| Fault | Test that catches it |
|---|---|
| messages sent before `Persist` | `TestMessagesFollowTheLog` |
| an error from `Persist` ignored | `TestFailedSyncStopsTheReplica` (by Raft's panic) |
| an entry that doesn't decode, or is too short, skipped | `TestBadEntryStopsTheReplicas` |
| Raft's index given to the state machine | `TestReplicasAgree` |
| the start's random number not checked | `TestOldEntryAnswersNoNewProposal` |
| other rules, a missing rules file, a bad configuration (4 faults) accepted | `TestStartRefusals` |
| no Expire commands | `TestExpireEndsLeases` |
| abandoned proposals kept | `TestAbandonedProposalsAreForgotten` |
| an entry over the limit accepted | `TestTooBigIsRefused` |
| bootstrap on a restart | `TestAcknowledgedResultsSurviveLeaderLoss` |
| `Faults` ignoring cuts, losses or delays (4 faults) | `TestFaults`, `TestMinorityCannotCommit` |
| `Isolate` keeping links; no `ErrOutcomeUnknown`; `CheckQuorum` off | `TestCutOffLeaderStepsDown` |
| a snapshot installed | `TestSnapshotIsRefused` (by Raft's panic) |
| `PreVote` off | `TestRejoiningReplicaKeepsTheTerm` |
| no default deadline | `TestProposeTimeoutBoundsAWait` |
| the log's sync removed | `TestAcknowledgedCommandsSurviveAPowerCut` |
| rules written before the log; rules not compared before it | `TestStartRefusals`, `TestCutShortNewStartCanBeRedone` |
| a new start with rules recorded allowed to create a log | `TestStartRefusals` |
| the log's lock ignored; the advice to replace given on any error | `TestStartRefusals` |

The first full run (on ffbea8a) caught 22 of 27. Its misses showed that the
bad-configuration cases were refused for other reasons (hence `ErrBadConfig`), and
that the runner ran the no-fsync fault in the log's package instead of the node's. A
later run showed that, with the directory checks removed, the relative-directory
cases reached the source tree; the log refused it without writing, and the test now
runs in its own directory. No check here is untested by a planted fault except the
directory syncs of `mkdirSynced` (not observable on a real file system) and the
result that wins over a deadline in `send` (a race no test forces).

### After the first review

An independent review of the first version found no blocker and five things to fix.
All five are fixed:

1. A snapshot in a Ready was made durable but not installed, so the replica would have
   gone on without its state. It now stops with `ErrSnapshot` first.
2. A proposal could wait for ever: a lost forwarded proposal is not sent again, and the
   transport's comment wrongly said Raft resends everything. Proposals now have a
   default deadline and end when the leader or the term changes, and the comment says
   what Raft does and doesn't resend.
3. The leader-loss test passed even with syncing turned off, since stopping a replica
   loses nothing. The power-cut test now fails when the log does not sync.
4. No test covered a missing rules file on a replica that is not new, and the state
   directory's parent was not synced after it was made. Both are fixed; the directory
   sync itself is not observable in a test on a real file system, and no test covers
   it.
5. No planted faults were listed, and turning `CheckQuorum` or `PreVote` off failed no
   test. The step-down and rejoin tests now catch both; the planted faults are below.

The smaller points, answered:

- `Start` did not check `ID` against `Peers`, duplicates, or the directories; it now
  does.
- Messages Raft refuses in `Step` are dropped without being counted. A metric for them
  comes with the service's metrics.
- A Raft invariant that breaks (`Panicf`) crashes the process. That is what I want: the
  process exits non-zero, and the replica restarts from its log.
- When a result arrives as the caller's deadline ends or the replica stops, the result
  now wins. No test forces that race.
- `Delay` with an impossible range panicked inside the random draw; it now panics at
  once with a message saying why.
- Results were checked only by their code; they are now also checked by vehicle.

### After the second review

A second independent review, of the fixed version, found no blocker and three things
to fix:

1. The bad-configuration cases in `TestStartRefusals` passed with the checks removed:
   a missing log or rules file refused them anyway. Start's checks now return
   `ErrBadConfig`, and the test asserts it (this was also found by the planted faults,
   and fixed before the review's answer).
2. The review said a new replica's first start, cut short between creating its log and
   recording its rules, could not be started again without wiping it by hand, and
   that a new start refused for other rules left a log behind. I changed the order so
   that a new replica recorded its rules first. The third review showed that this was
   wrong twice over: a log that holds nothing yet already counts as new, so the cut
   start could be redone all along; and recording the rules first let a refused new
   start write rules for a replica that is not new. The order is now the one under
   "How it works", and the third review's section says what each test shows.
3. The power-cut file system might let writes bypass the switch through methods it
   does not override. It does not: `wal.File` has only `Write`, `Sync` and `Close`, and
   of `wal.FS`'s methods the ones it does not override are reads, `MkdirAll` (whose
   directories the model keeps, as it says) and `Lock`.

The smaller points:

- `TestFaults` read the delivered messages while a timer could write them; it now
  holds a lock.
- The comments said Raft sends lost votes again; a lost vote is replaced by a new
  election. Both comments now say what is and is not made up for.
- The notes said a retried command "is applied once", which the test does not show;
  they now say what it does show.
- The power-cut test's callers stopped at any error, so a leader change before the
  cut could end every caller and fail the test for the wrong reason. They now go on
  until the power is off, and check each result's vehicle.
- Abandoned proposals are swept on the Expire cadence: with a long `ExpireEvery` they
  wait that long. In this service it is about a second, and `ProposeTimeout` bounds
  each one, so I keep a single cadence.
- For a replica that is not new, `Peers` is not compared with the configuration in its
  log: Raft takes the voters from the log, and `Peers` only bootstraps a new group and
  names the transport's addresses. A check against the log belongs with configuration
  changes, which replacing a replica needs.
- `ErrTooBig` compares the entry's data, envelope included, with `wal.MaxEntryData`,
  which is what the log limits (the data of one entry, 64 MiB); the record's own
  header is not counted against it.
- `TestMessagesFollowTheLog` checks the log as the loop sees it after `Persist`, not
  the disk; a sync that is missing is the power-cut test's to catch.

### After the third review

A third independent review, of the second round of fixes, found no blocker and three
things to fix:

1. With the rules recorded before the log, a new start refused with `ErrNotNew` had
   already written the rules file. A replica that is not new and had lost only its
   rules file (which refuses its start) could then be given other rules by one wrong
   start as new, and would replay its log with another lease. Now a new replica
   compares its rules first, writing nothing, then opens its log, and records the
   rules only once the log is accepted as new. `TestStartRefusals` starts such a
   replica as new with other rules: it gets `ErrNotNew`, and no rules file appears.
2. The power-cut test checked whether the power was off before it recorded a
   successful result, so a command acknowledged just before the cut could go
   unrecorded and unchecked. A successful result is now recorded first.
3. My notes from the second review claimed more than the test showed (see item 2
   there, now corrected). `TestCutShortNewStartCanBeRedone` shows that a start cut
   short after the log is created and closed, with or without its rules, can be redone
   as new, which was true before any of these changes; only its last case (other rules
   recorded: refused, and no log made) depends on the order.

The smaller points:

- Once Raft's first state has reached the log, a start cut short can't be redone as
  new (`ErrNotNew`); the replica is then started as not new, which no test covers
  yet. The comment in `Start` now says only what holds.
- A replica that is not new, started as new with other rules, now gets `ErrOtherRules`
  rather than `ErrNotNew`; either refuses it, and the notes say which comes first.
- The power-cut test's callers now wait a tick after an error, and report the
  replica's own error if it stops before the cut.
- The cut-off leader test's comment said "applied once"; it now says what the test
  shows.

### After the fourth review

A fourth independent review, of the third round of fixes, found no blocker and one
thing to fix, which matters most of all the reviews' findings: the explicit rule for
`ErrNoLog` had a hole. A replica whose log was lost but whose rules file survived
could be started as new with the same rules, and would bootstrap an empty log. With
an empty log it votes as if it had never acknowledged anything: in a group of three
where it and the leader held a committed command, the leader's loss and its vote
could elect the replica without the command, and the command would be overwritten.
Now a new start that finds rules recorded opens the log without creating it, and
gets `ErrNoLog` if there is none (after the sixth review, in one open; at first by a
probe before the real open). Once the log's `Open` with `Create` returns, the log and
its directories survive a power cut (the log's `TestCreateIsAtomic`, which creates it
under missing parents too), and the rules are written only after that, so recorded
rules with no log can only mean a lost log. `TestStartRefusals` starts such a replica
as new: `ErrNoLog`, and no log is made.

The smaller points:

- A start cut short in the middle of Raft's first `Persist` would leave entries
  without their hard state. A new group's first state (its configuration entries and
  hard state) fits in one frame, so `SaveAll` writes it as one `Save`, which the log
  keeps whole or not at all. Anticipated, not yet encountered; no test covers it.
- That a new start refused with `ErrNotNew` changes nothing in the log was a property
  of the storage, not checked here. `TestStartRefusals` now compares the names and
  bytes of the log's files before and after each refused new start: with the rules
  recorded and with them missing.

### After the fifth review

A fifth independent review, of the fourth fix, found no blocker and four things to
fix, all fixed:

1. The notes and `Config.New`'s comment said a lost log always refuses a start; that
   holds only while the rules file survives. Both now say that a replica that lost
   both can't tell, and only the operator stops it being started as new.
2. The before-and-after check of the log's files did not cover the refused start that
   goes through the probe; it now does.
3. The claim that recorded rules imply a durable log rested on the log's creation
   being durable once it returns; the notes now cite the log's test that shows it.
4. The probe added "replace it" to any error, so a replica started twice by mistake
   (its lock held) would have told the operator to replace a healthy replica. The
   advice now comes only with `ErrNoLog`.

I also added, on my own, a sentence on the probe: it closes the log before the real
open, and a process that takes the lock in between makes that open fail. (The sixth
review showed that this claimed too much; see there.)

### After the sixth review

A sixth independent review, of the fifth round of fixes, found no blocker and two
things to fix:

1. A bullet of the fourth review's section had slipped under the fifth's heading; it
   is back in its place.
2. No test had a log directory that exists but is empty, which is what a replaced
   volume looks like. `TestStartRefusals` now starts such a replica, new and not new,
   with its rules recorded: `ErrNoLog` both times, and nothing is written there.

The smaller points:

- The probe opened the log, closed it, and opened it again; a directory wiped in
  between (no lock is needed for that) would have been created afresh and started
  empty. There is now one open: a new start that finds its rules recorded opens the
  log without creating it, and requires it to hold no state.
- The narrower "replace it" advice was pinned by no test. `TestStartRefusals` now
  checks that a second start while the replica runs is refused without it, and that
  the lost-log refusal gives it.
- What a lost log can't stop is now said as "its log and its rules file", not its
  whole state directory: losing the file alone is enough.

### After the seventh review

A seventh independent review, of the sixth round of fixes, went through every
combination of recorded rules (none, the same, other), log (absent, an empty
directory, created and empty, holding state) and `New`, and found each one refused
as intended or started safely. It found nothing above a nit, so the reviews end here.
The nits:

- The second start while the replica runs was refused by `ErrNotNew`, so the log's
  lock was not what the test showed. A second copy started not new is now also
  refused, by the lock (`wal.ErrInUse`).
- The empty-directory case now also checks that the advice to replace the replica
  comes when it is started as new, and not otherwise.
- "How it works" and the `TestStartRefusals` bullet now say what the code and test do.
- A start not new on a log that was created but holds nothing (a first start cut short
  before its first `Persist`, then restarted without `New`) is not refused: the
  replica starts with no configuration. Alone it never elects anyone, silently; in a
  group of three it catches up from the leader, which is safe, since it acknowledged
  nothing. I keep it allowed, because that is how a replica will join an existing
  group once configuration changes exist; the operator's rule for a cut-short first
  start is to start it as new again. Anticipated, not yet encountered.

### Not yet

- Configuration changes beyond the ones a new group starts with: replacing a replica
  (the explicit rule for `ErrNoLog`) needs them, and comes with the failure test.
- Snapshots and compaction (and installing a snapshot a replica is sent), the gRPC
  transport, `cmd/assignd`, and the boot-ID marker's use in it.
- A count of the messages `Step` drops.

## 2026-12-22: the Raft node, part 4: the gRPC transport and `cmd/assignd`

The fourth part runs replicas as processes. Replicas send each other Raft's messages
over gRPC. Each replica is one `assignd` process that serves `AssignmentService` to
clients. It checks the boot-ID marker before it opens its log, and exits through the
marker when the log returns `wal.ErrUnsafe`. An AI tool wrote it
(`internal/raftnode/grpctransport.go`, `cmd/assignd`,
`api/geodispatch/v1/assignment.proto`), and I have not reviewed it.

### How it works

- **`AssignmentService`** (`api/geodispatch/v1/assignment.proto`) has four calls:
  `UpdateVehicle`, `Assign`, `Renew` and `Complete`.
  - Each call is one command proposed to the group, answered with the result of
    applying it on the replica that took the call.
  - Business refusals come back as a result code: `CONFLICT`, `STALE_SEQ` and the
    others. A request whose vehicle status is `UNSPECIFIED` is refused as `INVALID`.
  - The replica's own errors come back as gRPC codes.
    - `UNAVAILABLE` covers no leader, an unknown outcome and a stopped replica.
    - `DEADLINE_EXCEEDED` and `CANCELED` cover a call that ran out of time or was
      cancelled.
    - All three mean "retry the same request". `INVALID_ARGUMENT` (a command too big
      for the log) and `INTERNAL` (anything else) do not.
  - An `Assign` or `Complete` retried with the same idempotency key returns the first
    result.
- **The transport between replicas** is a gRPC service internal to a group,
  `geodispatch.raftnode.v1.Raft/Send`.
  - It is declared by hand in `grpctransport.go`, with etcd Raft's own message type,
    and not in `api/`: it is no client's API, and `buf`'s breaking-change rules
    should not hold it to one.
  - Each peer has a queue of 1,024 messages and one client stream. After a stream
    fails, a new one is opened 50 ms later. gRPC retries the connection itself, with a
    backoff from 50 ms up to at most 1 s apart.
  - Both sides send keepalives (every 10 s, 5 s to answer), so a stream to a peer
    that vanished without closing it ends.
  - A message may be up to `MaxMessage`: the log's largest entry (or Raft's batch
    limit, if that were larger) plus 1 MiB. Raft batches entries in a message while
    they fit in its batch limit of 1 MiB, and always sends at least one: a message's
    entries hold at most the larger of one entry and 1 MiB. gRPC's default of 4 MiB
    would refuse a large entry at every try.
  - `Send` copies each message and never blocks: when a peer's queue is full, the
    message is dropped as a lost message would be. The queues hold at most 1,024
    messages per peer, each at most `MaxMessage`.
  - A receiver drops a message addressed to another replica.
- **`assignd`** starts in this order:
  1. It reads its flags: `-id`, `-peers` (no default), `-listen` (default
     `127.0.0.1:50061`), `-data`, `-tmpfs-dir` (default `/dev/shm/geodispatch`),
     `-new`, `-tick` and `-expire-every`. It checks that `-id` is one of `-peers`,
     that each peer is `id=host:port` with a host (an empty one would listen on every
     interface without saying so; the unspecified address says it) and a port number, that
     `-listen` is the same, and that `-data` is absolute. Nothing checks
     that the addresses are on 127.0.0.1: the tests pass only 127.0.0.1 addresses.
  2. It follows any symbolic links in the log directory's path, then refuses it if it
     is not on a local disk, or if it is the root of a file system (a different device
     from its parent, or the same directory). Not a local disk means, by statfs's magic
     number: a memory file system (tmpfs, ramfs), whose files no power cut leaves; a
     network one (NFS, SMB, CIFS, SMB2, 9P, Ceph, AFS, kAFS, Lustre, Coda); a
     shared-disk cluster or parallel one (OCFS2, GFS2, GPFS, OrangeFS, BeeGFS); or a
     user-space or hypervisor-shared one (FUSE, which virtiofs also reports; vboxsf). The state directory, which holds the rules file and the marker's
     copy on disk, must be on a local disk too. A file system not in that list (ext4,
     XFS, btrfs, overlay, among others) is accepted. The
     second also refuses, conservatively, a directory bind-mounted from another file
     system and a btrfs subvolume; a bind mount within one file system is accepted.
  3. It refuses a relative `-tmpfs-dir`, makes that directory, reads the boot ID and
     runs the marker's `Check`, which refuses a tmpfs directory not on a tmpfs, and
     keeps the marker's lock until exit.
  4. It starts the replica, then serves Raft's messages on its peer address and the
     API on `-listen`.

  It exits with status 0 after SIGINT or SIGTERM and with 1 for any other failure, a
  bad flag included, except that a replica whose log failed unsafely
  (`wal.ErrUnsafe`, from `Start`, from the running replica or from closing its log)
  always exits through the marker, with status 3 (`bootmark.ExitStatus`).
  - Status 3 is used by nothing else: the flag package exits with 2 for a bad flag
    (here, 1) and Go's runtime with 2 after a panic.
  - Once the replica's main loop ends, whatever ended it, a failure already known is
    sent to the marker first, before the servers are stopped or the log closed,
    which could hang on a failed disk.
  - Every other exit after `Start` goes through `stopReplica`, which checks the
    replica's error before stopping it and again after, so a signal that arrives at
    the same moment as the failure cannot hide it. A replica that failed for another
    reason exits with 1, even if a signal came at the same moment.

### Decisions the AI tool made, for me to confirm

- **The internal transport is declared by hand**, not in `api/`, for the reason above.
- **One request and one response type per call**, each response holding an
  `AssignmentResult`, as `buf`'s standard lint asks.
- **The tests run replicas as processes by re-running the test binary.** This needs
  no separate build step, and a `-race` test run instruments the replicas too.
- **The marker's tmpfs directory defaults to `/dev/shm/geodispatch`.** On Kubernetes it
  will be a directory of the host's `/run`.
- **The transport has no TLS yet.** Here every address is 127.0.0.1; TLS between
  replicas comes before any deployment off one machine.
- **`MaxMessage`, the backoff (50 ms to 1 s) and the keepalives (10 s, 5 s)** are
  chosen to suit a group on one network; none is measured yet.

### How it is checked

- `TestThreeReplicas` runs three `assignd` processes on 127.0.0.1, each with a
  1-minute timeout and killed if the test dies.
  1. It makes an update and an assignment through replica 2.
  2. It kills replica 1 (SIGKILL), whichever replica led, and makes another update.
  3. It kills replicas 2 and 3 too, so every replica has crashed, and restarts all
     three from their logs.
  4. It retries the assignment through replica 1 with the same key: it gets the
     first assignment back, marked as retried. It repeats the second update: it is
     refused as `STALE_SEQ`, so that update survived the crashes.
  5. SIGTERM then stops all three, each with status 0.

  The replica killed first is whichever is replica 1, leader or not; killing the
  leader under load is the failure test's (Phase 1, a later part).
  SIGKILL ends the process, but keeps what the kernel has not yet written to disk:
  this test does not show that the log syncs. The power-cut test of the replica's
  loop does (`TestAcknowledgedCommandsSurviveAPowerCut`).
- `TestLostLogRefusesTheStart`: a replica started without `-new` and without a log
  exits with 1. `TestBadFlagExitsWith1`: so does one given a flag it does not know.
  `TestBadListenAddressIsRefused`: and one given `-listen :50061`.
  `TestStartRefusesBadArguments`: and one given an `-id` not in `-peers`, a relative
  `-data`, a `-data` on tmpfs (so the process itself runs the directory checks), a
  relative `-tmpfs-dir`, or a `-tmpfs-dir` on a disk (the marker's own check). A start
  refused for `-data` or a relative `-tmpfs-dir` makes nothing; an absolute
  `-tmpfs-dir` not on a tmpfs is made, then refused.
- `TestLogDirOnAVolumeRootIsRefused`: `/`, `/dev/shm` and a symlink to `/dev/shm`
  are refused; a directory inside a volume, one not made yet, and a symlink placed in
  `/dev/shm` that points inside a volume are accepted.
- `TestLogDirNotOnALocalDiskIsRefused`: each of the 19 refused file systems is
  refused by its magic number, and the list holds no other. The test's numbers are a
  second copy, typed from the kernel's headers and the out-of-tree file systems'
  sources: it catches a change to the list, not a number typed wrong in both;
  ext4, XFS, btrfs and overlay are accepted; the test's own
  temporary directory is accepted; the directory checked is the one a link points to;
  a state directory on NFS beside a log on ext4 is refused, as the state directory,
  and a log directory on NFS beside a state directory on ext4, as the log directory.
  The process tests put the replicas' data in a temporary directory on a local disk:
  the test's own, or one under the home directory where `/tmp` is a memory file
  system (as on some Linux distributions); with neither, they fail.
- `TestStopRoutesUnsafeThroughTheMarker`: `stopReplica` sends a failed log to the
  marker for a signal at the moment of the failure (before stopping the replica), for
  a failure as the replica stops, and for one as the log closes, each with status 3;
  a signal beside another failure exits with 1; a plain signal with 0.
- Two tests need the `faultinject` build tag, which CI's fault-injection job uses.
  - `TestFaultInjectionUnsafeLogExitsThroughTheMarker`: the running replica's log
    syncs fail after 8, and so does cutting the failed bytes off. The replica exits
    with 3 and says the marker keeps the log closed; its output shows that the running
    replica failed, and that it wrote the marker before it began to stop its servers
    (`assignd: stopping`, printed just before, is absent). Started again in the
    same boot, it refuses before it opens the log.
  - `TestFaultInjectionUnsafeOpenExitsThroughTheMarker`: a replica whose log fails
    unsafely while `Start` opens it exits with 3 the same way, before it serves, and
    is refused after.
- `TestEveryCodeAndStateIsMapped`: every result code and assignment state of
  `internal/assign` has its own value in the API, none `UNSPECIFIED`.
  `TestErrorsMapToCodes`: each of the replica's errors becomes the gRPC code above.
  `TestUnnamedStatusIsRefused`: an update with the status `UNSPECIFIED`, or a number
  the API does not name, is refused as `INVALID`, and records nothing.
  `TestRequestsMapToCommands`: each of the four calls becomes its command with every
  field of its request (both statuses included). `TestResultMapsEveryField`: a
  result reaches the client with every field, both assignments whole.
- `TestGRPCTransport`: messages reach their replica in order, as they were when sent; a
  message for another replica that reaches this one (another replica given its address
  by mistake) is dropped; after the receiver restarts on the same address, messages
  flow again.
- `TestGRPCTransportSendNeverBlocks`: a burst of 5,000 messages to an unreachable peer
  returns at once. `TestGRPCTransportCarriesTheLargestEntry`: a message holding an
  entry of the log's largest size arrives whole.

### After the first review

An independent review of the first version found 16 points; none was a defect in what
the tests show, but one was a conditional blocker.

1. **A signal at the moment the log failed could hide `ErrUnsafe`** (the blocker): the
   exit after a signal did not check the replica's error. Fixed with the `stop`
   function above.
2. **gRPC's 4 MiB message limit** would refuse a large entry for ever. Fixed with
   `MaxMessage` on both sides, and `TestGRPCTransportCarriesTheLargestEntry`.
3. **The transport never reports an unreachable peer or a snapshot's outcome to
   Raft.** Answered: with no compaction yet, no snapshot is ever sent, and a replica
   that is sent one refuses it (`ErrSnapshot`). Both reports come with the snapshots
   part.
4. **Reconnects had no backoff.** Fixed: gRPC's backoff, 50 ms to 1 s.
5. **No keepalives.** Fixed, on both sides.
6. **The misrouting test never reached the receiver.** Fixed: the test now gives
   replica 3 replica 2's address and waits for two messages before checking.
7. **No test of `ErrUnsafe` from `Start`.** Fixed with
   `TestFaultInjectionUnsafeOpenExitsThroughTheMarker`. Closing the log never syncs,
   so it cannot return `ErrUnsafe` today; `stop` checks it anyway.
8. **The test killed only one replica.** Fixed: it now kills all three.
9. **An `UNSPECIFIED` status.** Answered: `internal/assign` refuses it as `INVALID`
   (after the second review, `TestUnnamedStatusIsRefused` shows it).
10. **Unknown errors and `CANCELED`.** Fixed: unknown errors are `INTERNAL`, not a
    code that says to retry, and the API's comments say which codes mean "retry".
11. **No check that the log is on a local disk and not NFS.** Answered at first as
    not checked; after the second review, checked (see below).
12. **`freeAddr` can race another process for a port.** Answered: a nit; a lost race
    fails the test loudly, it cannot pass wrongly.
13. **A replica could outlive a test that died.** Fixed: replicas get SIGKILL when the
    test process dies.
14. **A replica's exit channel was read through a field that could change.** Fixed.
15. **These notes overstated the reconnects, the flags and the 127.0.0.1 addresses.**
    Fixed here.
16. **How much memory the queues may hold.** Answered: 1,024 messages per peer, each
    at most `MaxMessage`. In practice Raft sends small messages unless it is catching
    up a slow replica, and its own flow control (`MaxInflightMsgs`, 256) bounds that.

### After the second review

A second independent review, of the whole change, found no blocker, 8 points to fix
and 5 nits.

1. **The marker was written last**, after the servers were stopped and the log
   closed: on a failed disk, stopping could hang until a kill, and the restart would
   find no marker. Fixed: written at once.
2. **Status 2 also came from a bad flag**, and comes from a Go panic. Fixed for flags
   (status 1, `TestBadFlagExitsWith1`); after the third review, the marker has its
   own status, 3.
3. **The two fault tests did not show which path failed.** Fixed: the first checks
   that the running replica failed; the second that the replica never served.
4. **The first review's fix had no test.** Fixed: `stopReplica` and
   `TestStopRoutesUnsafeThroughTheMarker`.
5. **`MaxMessage` allowed for one entry, not a batch.** Answered and made explicit:
   a message's entries hold at most the larger of one entry and 1 MiB, and `MaxMessage` now follows
   both limits.
6. **The `UNSPECIFIED` status had no test.** Fixed: `TestUnnamedStatusIsRefused`;
   the state mapping also checks that nothing follows `Expired`.
7. **Links and bind mounts.** Fixed: links are followed first, a link that points
   inside a volume is accepted, and the bind mount wording above is corrected.
8. **"On a local disk" is a Raft-node item, and was not met.** Fixed:
   `TestLogDirNotOnALocalDiskIsRefused`. Snapshots, compaction and the configuration
   inside the snapshot are the next part's items, not this part's.
9. **The misrouting check depends on timing** (nit). Answered: a slow machine can
   only make the check miss a fault, never fail wrongly; the planted fault was caught
   in 3 of 3 runs.
10. **SIGKILL keeps the page cache** (nit). Fixed in the wording above.
11. **The API's retry wording** (nit): fixed, for an `Assign` without a key and for
    `Renew`.
12. **A peer address that does not parse ended its sender silently** (nit): `-peers`
    now checks `host:port`. `Send` copying a message the queue then drops is
    answered: it costs a copy only while a peer is cut off.
13. **`Pdeathsig` follows the thread that started the replica, and `/dev/shm` test
    directories outlive a test binary that is killed** (nits). Answered: an early kill
    fails a test loudly; the directories are removed by every test that ends.

### After the third review

A third independent review found one conditional blocker, 3 points to fix and 8 nits.

1. **No planted-fault evidence for the checks added after the second review** (the
   conditional blocker). Answered: the evidence was being made outside the diff; see
   "Planted faults" below.
2. **The marker was first only when the main loop ended through the replica's
   failure**: a signal that won the race stopped the servers and the replica first.
   Fixed: after the loop, whatever ended it, and in `stopReplica` before `Stop`.
3. **Status 2 still meant both the marker and a panic.** Fixed: status 3.
4. **tmpfs and ramfs were accepted, and some network and cluster file systems were
   missing; the state directory was not checked.** Fixed, as above. A deny list is
   kept rather than an allow list, so that a local file system not named (say, F2FS)
   is not refused.
5. **The batching wording** (nit): fixed above.
6. **A dangling link is taken as not made yet** (nit). Answered: the log's directory
   is then made by following the link, and fails there if the target can't be made.
7. **The directory tests checked only that something refused** (nit): fixed; they
   check which check refused.
8. **A stream to a peer that restarted loses the first message sent into it, and a
   client that can't be made ends silently** (nit). Answered: Raft resends what it
   needs (a lost message is a fault the protocol handles); `-peers` checks the
   addresses that would make the client fail.
9. **`-peers` accepted `:5001`** (nit): fixed.
10. **The API keeps gRPC's 4 MiB limit** (nit): the API's comment now says a request
    over it is refused with `RESOURCE_EXHAUSTED`, not to be retried.
11. **`TestThreeReplicas` can fail wrongly** if an update times out after it was
    applied and its retry gets `STALE_SEQ` (nit). Answered: it can fail on a correct
    replica, never pass on a wrong one; it has not happened in the runs so far.
12. **An `Assign` without a key** (nit). Answered: the state machine already refuses
    it as `INVALID`; the API's comment was wrong and is fixed.

### After the fourth review

A fourth independent review found one conditional blocker, 5 points to fix and 7 nits.

1. **No planted-fault results for the latest checks, and some checks with no planted
   fault** (the conditional blocker). Fixed: faults for the port and space checks,
   ramfs, OCFS2, the directory a link points to, the order of the marker and the
   servers, a failure beside a signal, and `-listen`; the results are under "Planted
   faults" below. One fault the previous run missed (`stop-ignores-replica-error`)
   is now covered by a replica that fails as it stops.
2. **The state directory's check could be skipped unseen.** Fixed: the test puts it
   on a faked NFS beside a log on a faked ext4.
3. **"Did not stop its servers first" was inferred from a line printed only at the
   end.** Fixed: `assignd: stopping` is printed just before the servers stop.
4. **The tests needed `/tmp` on a disk.** Fixed: `diskTempDir`.
5. **virtiofs, OrangeFS and BeeGFS were missing.** Fixed.
6. **Comments still said status 2.** Fixed.
7. **The refusal named the log directory for the state directory** (nit): fixed.
8. **"Every exit goes through `stopReplica`"** (nit): corrected above.
9. **`-listen` was not checked** (nit): fixed. The unspecified address stays allowed, as an
   explicit choice.
10. **`INVALID_ARGUMENT` was not in the API's retry guidance** (nit): fixed.
11. **A signal beside another failure exited with 0** (nit): fixed, 1.
12. **The leader is not killed deterministically** (nit): said above; the failure
    test's.
13. **`/` was no longer refused through the real entry point** (nit): the test checks
    both again.

### After the fifth review

A fifth independent review found no blocker, 3 points to fix and 4 nits; it found no
path where a failed log exits without the marker, with another status, or after
something that could hang.

1. **Most refused file systems had no test.** Fixed: the test lists all 19 by their
   magic numbers and checks the list holds no other.
2. **`Renew`, `Complete`, the offline status and most result fields had no test.**
   Fixed: `TestRequestsMapToCommands`, `TestResultMapsEveryField`.
3. **Some checks had no planted fault** (the close-time failure, the deadline code,
   the state mapping). Fixed: faults for each, and for the new tests.
4. **virtiofs reports FUSE's magic number**, so its own entry matched nothing (nit).
   Fixed: removed; virtiofs is refused as FUSE. (The fourth review's answer was
   wrong on this.)
5. **The notes overstated the state directory's test** (nit): corrected, and the
   test now also puts the log directory alone on NFS.
6. **`/` through the real entry point was checked only for a refusal** (nit): it now
   checks that the root check refused it.
7. **The stop test's description was out of date** (nit): corrected.

### After the sixth review

A sixth independent review found no blocker, 2 points to fix and 2 nits; again no path
where a known `wal.ErrUnsafe` exits without the marker, with another status, or after a
stop.

1. **The process's own refusals (the directory checks, `-id`, a relative `-data`) had
   no process test.** Fixed: `TestStartRefusesBadArguments`, with a planted fault
   for each.
2. **`TestLostLogRefusesTheStart` had no planted fault.** Fixed: a replica started
   as new whatever its flag.
3. **The magic numbers were said to come from `magic.h`** (nit): three come from
   out-of-tree sources and three from the file systems' own headers. Corrected.
4. **A second signal was swallowed** (nit). Changed, then changed back after the
   seventh review: a second signal that killed the process could interrupt the
   marker as it is written, which is worse. A replica whose stop hangs on a failing
   disk is ended with SIGKILL. If the failure was already known, the marker's tmpfs
   copy was written before its disk sync, so the kill leaves it in place for the boot;
   a stop that hangs before the log reported anything leaves no marker.

### After the seventh review

A seventh independent review found no blocker, 2 points to fix and 2 nits.

1. **The second-signal kill could interrupt the marker.** Fixed: reverted (see the
   sixth review's item 4).
2. **Three refusals had test inputs but no planted fault** (a peer given twice, a
   peer ID of 0, a failed log close). Fixed: a fault for each.
3. **A replica started with a relative `-data` ran in the source directory** (nit).
   Fixed: each test process runs in a temporary directory, and the refusal test
   checks that a refused start made nothing in its data directory.
4. **The marker's ID names the replica, not its group** (nit). Answered: Phase 1 has
   one group; with sharding, two groups' replicas could share a node's tmpfs, and
   the ID will carry the shard (in "Not yet").

### After the eighth review

An eighth independent review found no blocker, 2 points to fix and 2 nits, and again no
path where a known `wal.ErrUnsafe` exits without the marker.

1. **The seventh review's answers were filed in another part of these notes.** Moved
   here.
2. **The check that a refused start made nothing had no planted fault.** Fixed: a
   fault that makes the state directory before the checks.
3. **Some assertions had no planted fault** (nit): the result's reason and vehicle
   version now have one. The others (the output lines that show which path failed,
   the marker's cause, the order of messages on one link) are answered: each guards
   a test's own reading of what happened, and the path faults above fail through
   them or beside them.
4. **"A kill leaves the marker" holds only once the failure is known** (nit). Said
   so: a stop that hangs before the log has reported anything leaves no marker,
   because nothing was known to be unsafe.

### After the ninth review

A ninth independent review found no blocker, 2 points to fix and 2 nits, and again no
path where a known `wal.ErrUnsafe` exits without the marker.

1. **`-tmpfs-dir` was not checked here.** Answered and tested: the marker's `Check`
   (package bootmark) refuses a relative tmpfs directory or one not on a tmpfs, with
   its own planted faults in that package. `run` now also refuses a relative one
   before it makes the directory, and `TestStartRefusesBadArguments` covers both at
   the process level.
2. **Some checks had test inputs but no planted fault** (the 16-bit port bound, the
   root check only on a directory that exists, each half of the root test). Fixed: a
   fault for each.
3. **`tmpfsDir` skipped the process tests without `/dev/shm`** (nit). Fixed: it
   fails, as `diskTempDir` does.
4. **The package comment said every address defaults to 127.0.0.1** (nit): fixed.

### After the tenth review

A tenth independent review found no blocker, 1 point to fix and 3 nits, and again no
path where a known `wal.ErrUnsafe` exits without the marker.

1. **Two checks had no planted fault of their own** (that a relative `-tmpfs-dir` is
   refused before it is made, and the process-level refusal of a `-tmpfs-dir` on a
   disk). Fixed: a fault that makes the directory before the check, and one that
   turns off the marker's tmpfs check, each run against the process test.
2. **An absolute `-tmpfs-dir` not on a tmpfs is made before it is refused** (nit).
   Answered: said so above; the marker's `Check` makes it to look at it.
3. **The refusal test's comment** (nit): updated.
4. **The start-up order left out the tmpfs directory** (nit): added.

The planted-fault run on c2d5757 caught 60 of 61 faults. The miss was a volume-root
check that compares only inodes: `/dev/shm` and its parent `/dev` both have inode 1, so
that check still refused every root the test named. The test now also names `/proc`,
whose inode (1) differs from its parent `/` (2), so only the device comparison refuses
it. The run that shows this fault, and the two new ones, caught on the new commit has
not been made yet.

### Not yet

- Reporting an unreachable peer and a snapshot's outcome to Raft, with snapshots.
- A snapshot larger than `MaxMessage` will need its own streamed transfer.
- TLS between replicas, before any deployment off one machine.
- The shard in the marker's ID, with sharding.

## 2026-12-22: the Raft node, part 5: snapshots and compaction

The fifth part keeps the log from growing for ever. Each replica takes snapshots of its
state machine, saves them in its log and compacts the log; a leader sends a snapshot to
a follower too far behind; and a restarted replica starts from its latest snapshot. An
AI tool wrote it (`internal/raftnode/node.go`, `internal/raftnode/storage.go`), and I
have not reviewed it.

### How it works

- **Taking a snapshot.** After a Ready's committed entries are applied, a replica that
  has applied `SnapshotEvery` Raft entries (default 10,000) since its last snapshot
  takes one at the last entry applied.
  - Its data is a small JSON envelope, with a format version: the group's
    configuration and the state machine's own snapshot (versioned on its own, see
    part 1). The configuration is kept in the data, and not only in Raft's metadata,
    as the outline asks, so that the data alone is the replica's whole state.
  - `Storage.TakeSnapshot` saves it in the log (`wal.SaveSnapshot`: the file synced
    and renamed, then the record), compacts the log (`wal.Compact`: a new base segment
    holding what comes after the snapshot, then the old segments removed), and only
    then changes the memory Raft reads: the snapshot set, and the entries up to
    `KeepEntries` (default 5,000) before it dropped, so that a follower a little behind
    still gets entries rather than a snapshot.
  - A state whose snapshot would be larger than the log's largest entry (64 MiB) is not
    snapshotted, and the replica says so: no follower could receive it in one message
    (`MaxMessage`). The log then keeps growing; it is tried again after
    `SnapshotEvery` more entries.
- **Installing a leader's snapshot.** A Ready that carries a snapshot is checked first:
  its data must decode, in a format this version reads, with the configuration Raft's
  metadata gives, and the state machine must restore from it with this replica's
  timing rules. A snapshot that fails stops the replica with `ErrBadSnapshot`, before
  anything reaches its log. One that passes is saved (`Persist`, as before), then
  replaces the state machine, the count of commands applied and the configuration.
- **Reporting a sent snapshot.** After each Ready, a snapshot handed to the transport
  is reported to Raft as sent. The leader then probes the follower: one that received
  it takes the entries after it; one it never reached refuses them, and is sent a new
  snapshot. Without the report, a lost snapshot would leave the leader waiting for
  ever.
- **Restarting.** A replica whose log holds a snapshot restores its state machine from
  it before Raft starts, and tells Raft that the entries up to it are applied.

### Decisions the AI tool made, for me to confirm

- **`SnapshotEvery` 10,000 and `KeepEntries` 5,000**, chosen without a measurement
  yet; the outline's "snapshot time" measurement is still to come.
- **A JSON envelope for the snapshot's data**, with its own format version beside the
  state machine's.
- **A sent snapshot is reported as finished at once**, rather than when the transport
  knows it arrived: the probe that follows finds out either way, so the transport
  needs no report of its own.
- **A state too large to send is not snapshotted**, rather than sent in parts; a
  streamed transfer can come if the state ever grows that large.
- **The log is compacted at each snapshot, taken or installed from a leader**, so that
  the log on disk holds only what follows the latest snapshot.

### How it is checked

- `TestLaggingReplicaCatchesUpFromASnapshot`: with a snapshot every 20 entries and 5
  kept, a follower is stopped while 100 commands commit. The leader's log no longer
  starts before entry 50. The follower restarts, catches up by installing a snapshot,
  and ends with the same state as the others. Then every replica restarts from its
  own snapshot, with at least 80 commands applied, and the group commits another.
- `TestLostSnapshotIsSentAgain`: the first snapshot sent is dropped; the follower still
  catches up from a snapshot.
- `TestBadSnapshotIsRefused`: a snapshot whose data does not decode, one made with
  other timing rules, and one whose data holds another configuration than its metadata
  each stop the replica with `ErrBadSnapshot`, and none reaches its log. Its first
  subtest, "undecodable", is the old `TestSnapshotIsRefused`, kept unchanged but for the
  error's new name (`ErrSnapshot` became `ErrBadSnapshot`, because a snapshot is now
  refused only when it can't be restored). Two planted faults show that its own
  checks still catch what they caught before: one saves a leader's snapshot before
  restoring it ("the refused snapshot reached the log"), and one stops the replica with
  an error that isn't `ErrBadSnapshot`. Both are in the 2026-12-23 evidence
  (`proofs-snap2` and later). On 2026-12-23 I accepted the proposal (my answer 10) on
  that condition; I have not reviewed the change.
- `TestSnapshotDataFormat`: the envelope's round trip; a later or earlier format, an
  unknown field, and data that is not JSON are refused.
- `TestTooLargeStateIsNotSnapshotted`: with the limit lowered, no replica takes a
  snapshot, and the group goes on.
- `TestTakeSnapshotCompactsTheLog`: after a snapshot at 45 of 50 entries of 1 KiB, the
  log's segments hold less than 10 KiB, the memory keeps the entries after 40, and a
  restart starts from the snapshot with the entries after it.
- `TestAcknowledgedCommandsSurviveAPowerCut` now runs twice: as before, and with a
  snapshot and a compaction every 16 entries, so that the power cut can land in a
  snapshot's writes. Every acknowledged command survives both.

### After the first review

An independent review found no blocker, 4 points to fix and 7 nits.

1. **The size limit counts only the snapshot's data.** The log puts no limit on a
   snapshot: the limit is for the message to a follower, and each Raft message is sent
   on its own. `MaxMessage` leaves 1 MiB above the largest data. A new test,
   `TestLargestSnapshotFitsAMessage`, shows that a message with the largest snapshot,
   with every other field and a nine-member configuration at its largest, fits.
2. **Installing a leader's snapshot had no test against a power cut.** The log already
   raises its commit index to a snapshot's when it records one, and drops the entries
   the snapshot replaces, as Raft does (`setSnap` in the log). So a cut after the
   snapshot is saved but before the hard state reopens with the snapshot and a commit
   index Raft accepts. `TestPowerCutDuringASnapshotInstall` now cuts the power after
   each write of an install, reopens the log and starts Raft from it. Every cut
   reopens either the old log or the snapshot, never anything between.
3. **The power-cut test's guard counted any lost file.** It now counts bytes lost from
   the log's segments apart from those lost from snapshot and temporary files. The run
   without snapshots needs log records lost, as before. The run with snapshots accepts
   either, since a cut in a snapshot's writes is what it is for. Each write of a
   snapshot is now cut on purpose too: `TestPowerCutDuringTakeSnapshot` cuts after each
   write of `TakeSnapshot`, and every entry and the commit index survive each cut.
4. **The notes claimed results not yet run, and an out-of-date status.** The planted
   faults are now run, and the text above names their evidence. The evening entry below
   has a later note.

Nits:

- The too-large-state test restores the limit after the replicas stop, and checks that
  the log was not compacted. Raising the limit mid-run to see a snapshot follow would
  race with the replicas reading it, so that part is not tested.
- The lagging-replica test now checks that each restarted replica's log begins after
  its snapshot. That the log on disk is compacted is `TestTakeSnapshotCompactsTheLog`'s
  (the second review found the first check could not fail; see below).
  A start that finds an undecodable snapshot in its own log is still not tested; it
  goes through the same `restore` as a leader's snapshot.
- Snapshot data followed by anything else is refused.
- Not changed, but written down here: proposals waiting when a snapshot is installed
  get their answer only when their time runs out, and that answer is still "outcome
  unknown". Taking a snapshot blocks the replica's loop while the state is encoded and
  written (the second review adds: so does installing one). Around a snapshot, the
  memory used is a few times the state's size (the second review corrects the count
  below). Reporting a snapshot as sent before it arrives can
  cost a second send if the transport reorders messages. The Phase 1 measurements will
  include the time a snapshot takes.

### After the second review

A second independent review found no blocker, two should-fix items and eight nits.

- **Should-fix: an installed snapshot did not compact the log.** Only a snapshot the
  replica took did, so after a partition a follower kept the entries the leader's
  snapshot replaced on disk, and replayed them at every restart, until its own next
  snapshot. Now `Persist` compacts the log after it saves an installed snapshot and the
  hard state, before the memory Raft reads changes. `TestInstalledSnapshotCompactsTheLog`
  checks that the first segment is gone and the segments shrink from over 50 KiB to
  under 4 KiB; `TestPowerCutDuringASnapshotInstall` now cuts the power after each of 4
  writes (3 before), the compaction's included, and every cut still reopens as the old
  log or the snapshot. The lagging-replica test's check that the restarted log begins
  after its snapshot could not fail (memory always begins there after a snapshot); it
  now checks on disk that each replica's first segment was removed.
- **Should-fix: the notes claimed a gate result before it existed.** A paragraph at the
  end of the 2026-12-22 evening entry said #17 had been through its gate; it is
  removed, and the gate's outcome goes in the 2026-12-23 entry once it is known. A line
  that read as if I had accepted the change itself now says I accepted the proposal.
- Nits answered: a snapshot is refused while the replica's configuration is not yet
  known (a restart before the configuration entries apply again; unreachable today);
  the too-large-state test now requires a refused snapshot (`Status.Refused`) rather
  than passing if no snapshot were ever tried; a round trip with `<`, `&`, `>`, U+2028
  and U+2029 in a vehicle ID, which the JSON envelope escapes, restores the same state.
- Nits written down, not changed:
  - Memory. At a snapshot the state is copied by the machine's encoder, by JSON's
    working buffer and its result, by the Raft encoding, and by the memory storage's
    clone, which is discarded; each send to a follower clones it again. A state over
    the limit is still encoded in full every `SnapshotEvery` entries before it is
    refused, so the peak follows the state's size, not the limit. Checking the
    machine's size before building the envelope would avoid that.
  - Installing a snapshot blocks the loop too (restoring, then writing up to 64 MiB),
    which could start an election; CheckQuorum and PreVote limit the damage. The
    planned measurements include the install's time.
  - The power-cut tests start from one segment and no earlier snapshot, so some states
    are not produced by a cut here: several old segments, an older snapshot file
    being removed, an install over an existing snapshot. The log's own
    `TestCompactIsAtomic` cuts at every call of a compaction, also with a base segment
    of several frames; the rest is by reading `wal.go`.
  - In the power test, a fresh segment's whole size counts as log records lost,
    although it holds only a header, the hard state and the snapshot's position. With
    64 MiB segments no test rolls a segment today.

### Not yet

- Measuring snapshot and compaction times, with the failure test.
- Reporting an unreachable peer to Raft (it would only stop the leader from sending
  entries to a peer that is down, within Raft's flow control anyway).
- Sending a snapshot larger than one message.

## 2026-12-22: where Phase 1 stands, evening

An AI tool did this evening's work while I was away, and merged what it merged after
automated review, without my review. Nothing below has been reviewed by me.

Merged into main since "where Phase 1 stands": my answers to the open questions (#9),
the log's fourth-review fixes (#10), a test that a rider may hold several assignments
(#11), one error for each log rule with the record-level damage tests (#12), the
boot-ID marker that keeps a replica closed after a failed write (#13, part 1), the log
as etcd Raft's storage with the explicit "new replica" rule for a missing log (#14,
part 2), and the replica's loop with a fault-injecting transport (#15, part 3).

Open, not merged:

- **#16, part 4: three replicas as processes** (`cmd/assignd`, the gRPC transport and
  the assignment API). Ten independent reviews; none found a way for `wal.ErrUnsafe` to
  exit without the marker. The last planted-fault run caught 60 of 61 faults; the test
  that missed one was changed afterwards, and the run that shows it catching that fault
  has not been made. Until it is, the merge gate is not met.
- **#17, part 5: snapshots and compaction**, a draft. Its tests pass, but its planted
  faults, race run and independent review are still to do.

Not started: the failure test, the Porcupine check, the TLA+ model and the Phase 1
measurements. The outline's section 2 targets still wait for my approval.

## 2026-12-23: the replicas' service in a .proto file

The replicas sent Raft's messages to each other through a gRPC service written by hand
in Go (a hand-made service description, with an empty reply). I asked for it to move
into a `.proto` file under an internal package, with buf's lint and breaking-change
checks, like the public API. An AI tool made the change; I have not reviewed it.

### What changed

- `internal/raftnode/proto/geodispatch/raftnode/v1/transport.proto`: the service
  `RaftService` with one client-streaming call, `Send(stream SendRequest) returns
  (SendResponse)`. Each `SendRequest` holds one Raft message (`raftpb.Message`). The Go
  code is generated beside it, from its own template (`buf.gen.raftnode.yaml`), since
  `buf.gen.yaml` writes under `api/`.
- **The wire changes.** The stream used to carry `raftpb.Message` itself and reply with
  `google.protobuf.Empty`; now each message is wrapped in a `SendRequest`, and the reply
  is `SendResponse`. buf's STANDARD lint requires a request and a response message of
  their own for each call, which keeps room to add fields later without changing the
  call. A replica of the old build and one of the new can't talk. Nothing is deployed,
  so nothing breaks; from now on the breaking check guards this service too.
- `third_party/etcd-raft/raft.proto`: an unchanged copy of etcd Raft's own message
  definitions, which the service imports. It is etcd's, so it is not linted; but it is
  what is inside each `SendRequest` on the wire, so it is checked for breaking changes
  like our own modules. `tools/check-vendored.sh` checks that it is the file in the
  etcd Raft module go.mod requires: when go.mod moves to a new etcd Raft version, the
  copy must follow, and the breaking check then fails if the new messages break the
  old ones. The Go code for those messages still comes from that module.
- The transport's Go code uses the generated service: the server embeds the generated
  "unimplemented" server, and drops a request without a message or with a message for
  another replica, as before. `MaxMessage` already had room for the wrapper's few bytes;
  the largest-entry test sends through it, and the largest-snapshot test (from part 5)
  now measures the message inside its `SendRequest`.

### The checks

- `buf lint` covers both modules of our own.
- `tools/check-breaking.sh` takes the modules from buf.yaml (`buf config ls-modules`)
  and compares each with the same module in the base commit, since buf can't compare a
  workspace of three modules with one of one. A module the base's buf.yaml lists that
  buf.yaml no longer does fails (deleted or moved), and so does a module with no
  self-test in the script. Each self-test deletes a field from a copy of the tree and
  requires buf to report it, by the same comparison the real check makes: against the
  base's copy of the module when it has one, and under the base's rules too when
  buf.yaml changed. A module the base doesn't have is accepted only if it never existed
  in its history. A shallow clone is refused, since the history may be missing.
- `tools/check-generated.sh` takes the modules from buf.yaml too, requires each (but the
  vendored one) to be the input of a `buf.gen*.yaml` template, deletes the generated
  files, runs every template, and fails on any difference, which includes a file no
  template makes any more, or on any file the generators change outside the modules
  (a template whose output moved).
- `tools/check-vendored.sh` compares the copy of `raft.proto` with the module's, after
  checking that a changed copy is refused by the same comparison, and requires the
  directory to hold only that file and its README.

### After the first review

An independent review found no blocker, three should-fix items and five nits. The
should-fix items: the etcd Raft messages, the part that is actually on the wire, were
left out of the breaking check while the comments said the service was safe across a
rolling upgrade; the list of modules was written in the script, so a module dropped
from buf.yaml or moved would never have been compared; and the self-test compared the
tree with a copy of itself, not the way the real comparison runs against the base
(with the base's rules), so it proved less than it claimed. All three are answered as
described above, as are four nits (shallow clones, outputs outside the two
directories, the vendored directory's contents, a test comment). The fifth nit, the
date of this entry, needs no change: the work was done on 2026-12-23, UTC.

### After the second review

A second review found no blocker, one should-fix item and five nits. The should-fix:
renaming a whole package, a common way to version a service (`v1` to `v2`), passed
the breaking check, although it changes every method's path, so old and new replicas
could no longer talk. `PACKAGE_NO_DELETE` is added to the breaking rules (it applies
to the public API too), with a self-test that renames the internal service's package.
The nits: check-generated now works from buf.yaml's modules and every template, and
deletes the generated files before it regenerates them; the vendored directory's
listing is sorted the same way in every locale; a self-test whose line the base lacks
fails instead of quietly testing less; the base's copy is checked to hold every file
(`git archive` obeys `export-ignore`); and four comments now say exactly what the code
does.

## 2026-12-23: a check that commits use my noreply address

One commit on main (d5a3f53, a merge) was made with a private address instead of my
GitHub noreply address. I'll deal with that commit myself; history is not rewritten
here. This check finds a wrong address in a pull request or a push and turns CI red; it
can't stop one. An AI tool wrote it, and I have not reviewed it.

### How it works

`tools/commitemails` reads the commits CI is checking and fails if one has an author or
committer address other than my noreply address. It runs in the security job, which
already fetches the whole history.

- **Which commits.** A pull request is checked for every commit of its head that its
  base branch, as CI fetched it, doesn't have. The base commit GitHub recorded with the
  event can be older, and then main's own later commits would count as the pull
  request's. A push to main is checked for the pushed commits (before..after). A push
  to a `phase0/**` branch, the only other branches push CI runs on, is checked for
  every commit main doesn't have, which also covers a new branch and a force-push. Any
  other branch is checked only once a pull request is open for it. The weekly run and a manual run on main check main's
  tip; a manual run on another branch checks what main doesn't have. So d5a3f53, which
  is already on main, fails no run; a scan of the whole history would have failed every
  run until that commit was gone. Any other event is refused, so a trigger added later
  can't pass by checking the wrong commits.
- **GitHub's merges.** When a pull request is merged with a merge commit, GitHub makes
  the commit and records its own noreply address as the committer. Those commits
  are accepted only if they are merges of exactly two commits and their author is my
  address. A plain commit with GitHub as its committer is refused. Anyone could write
  that committer address on a merge they make locally; that leaks nothing, so I accept
  it.
- **What it can't do.** A red pull request blocks a merge only if the check is
  required, and GitHub's merge commit is first checked after it is on main. GitHub's
  author address on that commit comes from my account's email settings. So my account
  keeps "Keep my email addresses private" and "Block command line pushes that expose my
  email" on, and the check is what catches a mistake that gets past them. A branch
  pushed without a pull request (other than `phase0/**`) is never checked: my flow
  pushes a branch before opening its pull request, so that first push is checked only
  when the pull request opens. If I rewrite main to remove d5a3f53, the push that does
  it usually fails the check with status 2, because the commit main pointed to before
  is gone and its range can't be read; if another branch still holds that commit, the
  rewritten commits are checked instead. Either way it fails closed, and the run after
  it passes.
- **Exact comparison.** Addresses are compared ignoring the case of ASCII letters only.
  Unicode case folding would let a look-alike (a long s for an s) pass. The addresses
  are read with git's `%ae` and `%ce`, which a `.mailmap` never changes (only `%aE` and
  `%cE` follow it), so a `.mailmap` in a pull request can't rename an address;
  `--no-use-mailmap` only makes that explicit. `-want` must be shaped like a noreply
  address: digits, a plus, a name, then the domain.
  Every commit ID must be a full ID, and the base branch a plain name, so that git can
  never read a value as an option. Replace refs are ignored, so a replacement can't
  stand in for a commit (CI doesn't fetch them, so this is for local runs).
- **It checks itself.** CI runs the tool and the workflow from the commit it checks, so
  a change that broke them would be checked by the broken version. The check guards
  against mistakes, not against someone who can push.
- **No address in the repo or the log.** My address contains my account name, so it is
  not written in the repo: CI builds it from GitHub's context (`repository_owner_id` and
  `repository_owner`). The tool never prints an address it refuses, because CI logs are
  public. It names the commit and says which address is wrong.
- **It fails closed.** A missing argument, an unreadable commit or a git error is exit
  status 2, never a pass.

### How it is checked

The tests build throwaway repositories with planted commits made with another address,
as the author and as the committer. They check every event, a planted commit deep in a
range, GitHub's merges, a new branch, bad arguments, and that the refused address is not
printed. Each rule has a planted fault in the tool; the runs are saved in the evidence
directory for 2026-12-23 (`proofs-emails*`, the last on this pull request's final
commit). The tool was also run on this repository's real history, built from this pull
request's last code change, and saved in `emails-real-history-2`: as pushes to main,
bddbf6a..dd50776 and a7bd366..dd50776 (both hold d5a3f53) are refused, and
dd50776..787d495, the 54 commits since with GitHub's merges among them, is accepted; so
is a weekly run on 787d495. The output holds no address. Turning off signature output has no planted fault: it
only matters with a signing key in the user's git config.

## 2026-12-23: loopback addresses only, until TLS

I accepted having no TLS in Phase 1, on the condition that `assignd` refuses any
address beyond the machine while TLS is off. An AI tool made the change; I have not
reviewed it.

### The rule

- `assignd` starts only if `-listen` and every address in `-peers` is a loopback IP:
  in 127.x.x.x (also written IPv4-mapped, ::ffff:127.x.x.x), or ::1. It checks this
  after reading its arguments and before it touches its data directory, and exits
  with status 1, naming the address.
- A name is refused, `localhost` included, because a name can resolve to any address.
  So is the unspecified address (`::`, or its IPv4 form), which listens on every interface.
- Why: without TLS, anyone who can reach a replica's address can call its API, and Raft
  trusts every message it receives, so a forged message could change the group's
  state. On loopback only processes on the same machine can reach it.
- **TLS is required before any deployment on more than one machine**, and in fact
  before any deployment where the replicas don't share one network namespace: kind
  (one machine, but a pod each), EKS, or replicas on two hosts. Building it means mutual TLS between replicas and TLS for
  clients; the loopback rule is then lifted only when TLS is on.

### Tests

- `TestOnlyLoopbackAddresses`: 127.0.0.1, other 127.x.x.x addresses, ::1 and the
  IPv4-mapped loopback address are accepted. Refused, for `-listen` and for a peer,
  with the address named: the unspecified address in both forms, addresses just
  outside 127.x.x.x, private and link-local IPv4 addresses, IPv4-mapped forms of
  non-loopback addresses, `localhost`, a name, a documentation IPv6 address, a private
  (unique local) IPv6 address, an empty host, and link-local IPv6 addresses with and
  without a zone. Every address other than loopback is built from its bytes in the
  test rather than written, since the project keeps IP addresses out of its files (the
  leak scan enforces that only for IPv4).
- `TestNonLoopbackAddressIsRefused`: the process exits with 1 for a non-loopback
  `-listen` (IPv6 and IPv4), for a non-loopback peer, and for a non-loopback address of
  its own in `-peers` (where Raft listens), and has made neither its log nor its state
  directory (the boot-ID marker's lock is in the state directory, so the check runs
  before the marker; the planted fault rule-after-marker shows it).
- The help of `-listen` and `-peers` states the rule.

### The file systems the log refuses

My answer 9 accepted the refused list, to be documented. `assignd` runs on Linux only.
It refuses a data directory on any of these file systems, by the magic number
statfs(2) reports (`notLocal` in `cmd/assignd/mount_linux.go`):

| Kind | File systems | Why |
|---|---|---|
| Memory | tmpfs, ramfs | Nothing survives a power cut. |
| Network | NFS, SMB, CIFS, SMB2, 9P, AFS, kAFS, Coda | Syncing files and directories, and flock(2), don't follow a local disk's rules. |
| Cluster and parallel | Ceph, Lustre, GPFS, OCFS2, GFS2, OrangeFS, BeeGFS | The same. |
| User space and hypervisor shares | FUSE (virtiofs reports FUSE too), vboxsf | The same. |

It also refuses a log directory that is the root of a file system, where mkfs leaves
`lost+found`, which the log would refuse as a file it doesn't know. This also refuses,
conservatively, a directory bind-mounted from another file system and a btrfs
subvolume; a bind mount within one file system is accepted. Any other file system is
accepted: ext4, XFS and Btrfs, and also overlay. Overlay's layers are not checked: an
overlay whose upper layer is a tmpfs would be accepted and lose everything in a power
cut. That is a known gap.
`TestLogDirNotOnALocalDiskIsRefused` compares the code's list with a second copy of it
in the test, runs the refusal for every one of them, and the acceptance for ext4, XFS,
Btrfs and overlay. Nothing checks this table against the code; it was compared by hand
on 2026-12-23 (19 file systems).

## 2026-12-23: the Phase 1 failure test

An AI tool wrote this, and I have not reviewed it.

The outline's Phase 1 failure test: "kill the leader under load; measure write
unavailability; check no acknowledged assignment is lost; a lagging replica catches up
from a snapshot." It is `TestFailureLeaderKilledUnderLoad` in
`cmd/assignd/failure_test.go`, with the checks in `check/history`.

### What one run does

1. Three `assignd` processes on 127.0.0.1, with `-snapshot-every 20 -keep-entries 100`,
   so the log is compacted often, and a replica that misses a few hundred entries must
   install a snapshot.
2. The leader is found from the replicas' own log lines ("replica N is the leader at
   term T", with the time each was logged; the highest term wins). Replicas also log
   every term they reach and every time a leader stops leading. One follower is
   stopped: it will lag behind.
3. Four clients run assign and complete cycles, each on its own vehicle and with its
   own rotation over the three replicas, and every call is recorded with its start, end
   and outcome. A call whose outcome is not known (UNAVAILABLE, DEADLINE_EXCEEDED,
   CANCELED) is sent again with the same idempotency key, to the client's next replica,
   until it has a result; each try has 300 ms and is a recorded operation. A call
   refused with any other error, UNKNOWN included (the replica never sends it), stops
   its client, and the checks report it.
4. Once 2,000 writes have been answered under load, the stopped follower restarts. The
   leader, which keeps 100 entries and snapshots every 20, has compacted its log past
   anything the follower can still get from the appends queued for it (below), so the
   follower must install a snapshot; the test waits for its "installed a
   snapshot" line, with the leader still running, and then for it to answer a write
   itself, which it does only once it has applied that write and everything before it.
5. With all three replicas running, the leader is killed with SIGKILL, and the load
   goes on for 2 s. The kill counts only if no replica had logged a term above the
   leader's, and the leader had not logged stepping down, before it. The two replicas
   left are a majority, so the time until writes are answered again is the failover
   itself.
6. The load stops. The third replica is killed, and the killed leader comes back from
   its disk. Every write committed after the kill was on both replicas left, so only
   the lagging replica holds them all, and it must win the election. The read-back is
   sent to the lagging replica alone: a replica answers with the result of applying the
   command on its own state machine, so the answers come from the state it built from
   its snapshot. Installing a snapshot is not enough: the state it built must be right.
7. Every acknowledged assign is sent again, exactly as it was. It must come back as a
   retry of the same assignment, with the same fencing token; the assignment it names
   must still exist; and where the client's complete was acknowledged, it must be
   completed. There is no read API yet; the idempotency key is how the test reads an
   assignment back.

`check/history.Check` then reports a problem for each of these: no replica killed; no
leader known at the kill; the replica killed was not the leader; the term lines missing;
an election begun, or the leader stepped down, before the kill; no write in flight at the
kill and none answered in the 200 ms before it (the kill was not under load); no leader
logged after the kill at a higher term, other than the killed one and the one before (checked apart
from which replica the test meant to kill); no replica left behind; the lagging replica
caught up without a snapshot; the read-back served by a replica other than the lagging
one; an assign that succeeded with no assignment; an acknowledged assign not read back,
read back refused or different, or its assignment gone;
an acknowledged complete lost; a complete refused; any call refused with an error; no
write answered after the kill; a client with no write answered after the kill; a write
started after the kill answered before the new leader's line (no write can be committed
before there is a leader); nothing acknowledged at all (a run that checked nothing).

Write unavailability is the longest, over the clients, of the time from the kill (taken
just after the signal is sent) to the end of the client's first write started after the
kill that got a result: every client must resume, so one fast client can't hide the
others. Each client's time is reported, and so are the time to the new leader's
"is the leader" line and to the first answered write from any client. The longest gap
between two answered writes over the whole run is reported beside them.

The replicas' log lines are read by `check/history` (`ParseLog`, then `Run.FromLogs`),
which unit tests cover on canned lines, one case for each filter (a step-down after the
kill, at an older term or by another replica does not count; a term reached at the kill
does not; an install by another replica, or before the lagging replica's restart, does
not; the first election after the kill is the earliest line). A line in a known shape
whose time or number does not parse is an error, so that a change in the format can't
make the checks see nothing.

### Known-bad runs, run for real

The test also runs three real runs that must fail the checks, and passes only if each
is flagged with exactly its own problems, and no other:

- the kill hits the other follower, so the leader is never killed ("the leader was not
  killed" and "no new leader after the kill");
- `-snapshot-every 1000000`, so the lagging replica catches up from the log ("caught up
  without installing a snapshot");
- the clients pause, nothing is in flight, and the kill comes 400 ms after the last
  answered write ("the kill was not under load").

Each run saves, where `GEODISPATCH_FAILURE_OUT` names, a summary (JSON) and every
operation with its start and end in milliseconds from the kill (CSV): what a failover
chart is drawn from.

`check/history` has its own unit tests: a good run, and one known-bad run for each
check.

### For this, the replica gained

- four log lines in `internal/raftnode`: when a replica reaches a new term, becomes the
  leader, stops being the leader, and installs a snapshot;
- two `assignd` flags, `-snapshot-every` and `-keep-entries`, passed to the replica's
  config (0 keeps the defaults).

### What it does not cover

- One kill per run, of one process. No partitions, delays or message loss here: those
  are in the fault-injecting transport's tests.
- Unknown outcomes include calls refused because the replica was down, which certainly
  did nothing. The test does not tell those apart; it only needs every acknowledged
  assign to survive.
- The numbers come from a laptop under WSL, with a 20 ms tick: they show the test works,
  not what the service would do in production.
- A restarted replica reuses its old 127.0.0.1 ports. If another process takes one in
  the meantime, the restart fails and so does the test (a false failure, never a false
  pass). `TestThreeReplicas` has the same exposure.
- Log times are local wall-clock times, compared with the test's own clock. A clock
  step during the run (the host waking from sleep, a daylight-saving change) could put
  a line on the wrong side of the kill: a false failure or, in principle, a wrong
  leader; it has not happened in the runs so far.

### After the first review

The first review found that the run killed the leader while one of the other two
replicas was still stopped. That left no majority until the test restarted it, so the
"unavailability" measured mostly a sleep in the test. The run now lets the lagging
replica catch up before the kill, and kills the leader with all three running. The
review also found that "the leader was killed" compared two values the test set itself;
the leaders are now taken from the replicas' timestamped log lines, and the new-leader
check stands apart from it. Several checks gained known-bad cases of their own.

### After the second review

The second review found that the read-back went to all three replicas in turn, so some
of it was answered by the killed leader's own state, rebuilt from its disk, and not by
the lagging replica's: it now goes to the lagging replica alone. It found that the
replica taken for the leader could already have stepped down, with an election under
way and nothing logged; replicas now log every term change and every step-down, and the
kill is checked against both. So that these checks cannot pass by silence, missing term
lines are a problem of their own, and `TestStepDownIsLogged` kills both followers of a
leader and requires its step-down line. Known-bad runs must now be flagged with exactly their own
problems. A read-back must also answer OK, and an assign that succeeds without an
assignment is a problem.

### After the third review

The third review found that the term and step-down lines were read right after the
kill, while a line logged just before it could still be in the pipe from the replica:
they are now read after the victim has exited and the load has stopped, and the leader
before the kill is read again then. It found that nothing required the kill to happen
under load: a write must now be in flight at the kill, or answered in the 200 ms before
it. And it found that "the lagging replica caught up before the kill" was claimed, not
checked: the lagging replica must now answer a write itself before the kill.

### After the fourth review

The fourth review found that the outage ended at the first answered write from any
client, so it passed if one client resumed, and included each client's own waits (a 1 s
deadline per try, one rotation shared by all). Every client must now resume, each one's
time is reported with the election's, tries have 300 ms, and each client keeps its own
rotation. It found that the log-line filters and the under-load rule had no known-bad
input: the filters moved into `check/history` with unit tests, and the under-load rule
has its own real known-bad run. And it found that the planted lost completion was caught
for its own reason in only one run of three: the others failed earlier, waiting for the
lagging replica's snapshot. The plant now acknowledges a complete without applying it,
which keeps the state valid, and every planted fault must now fail with its own message
in each of three separate runs.

### After the first CI run

The first run of this test on GitHub's runners (the night's runs had started no job)
failed in the race job, and the same way on my laptop under `-race` with the test held
to 2 CPUs: the lagging replica's write before the kill timed out, try after try, or
found its first try applied and was refused. Three causes, each fixed:

- A replica that installed a snapshot never answered the writes it was waiting on, as
  their entries were inside it. That is a bug in `internal/raftnode`, fixed in its own
  pull request (#28): they now get an unknown outcome at once.
- With 5 entries kept before each snapshot, the restarted replica under `-race` kept
  falling behind again while it installed one: 52 snapshots in 15 s in one run. The
  leader now keeps 100, and the replica still has to install a snapshot (next).

The second CI run failed too, in the run where the leader is never killed: the replica
did not install a snapshot within 20 s, and it failed the same way on my laptop under
`-race` on 2 CPUs, in about one run in three, also with a wait for 300 answered writes
in place of the fixed 1.5 s. Logging each message on both ends of the transport, in a
throwaway copy, showed why: the restarted replica got only appends and heartbeats, and
no append was rejected. The leader's transport queues the messages for a peer that is
down (up to 1,024), and Raft keeps up to 256 appends in flight; after the restart the
queued appends arrive in order, and when they reach past the start of the leader's
log, the replica catches up from them, and needs no snapshot. With four clients, each
with one call open, and the leader's lease expiry, an append holds at most 5 entries,
so the queued ones reach at most 1,280 entries past the replica's last. The test now
waits for 2,000 answered writes, each an entry, which puts the start of the leader's log
(100 kept, a snapshot every 20) well past that. The planted fault that restarts the
replica at once (`lag-writes-none`) shows the wait is what makes the snapshot needed.
That queue is safe for Raft (the appends are in order and from the leader's term) and
is not changed here.
- The test sent that write again after a try timed out, and refused STALE_SEQ, which the
  second try gets when the first was applied. Now a try with an unknown outcome is sent
  again, the same write, and STALE_SEQ counts only after such a try.

### Numbers from one run

From a run of the test at the commit that merged main, with #28, into this branch after
the first CI run's fixes, on 2026-12-23, saved outside the repository: three replica processes on one laptop (WSL, 16 logical
CPUs, a 20 ms tick), four clients, not a distribution, and nothing of it on AWS.

| | |
|---|---|
| Operations recorded / assignments acknowledged / outcomes unknown / refused | 1,289 / 633 / 25 / 0 |
| The new leader's line, after the kill | 324 ms |
| The first write answered, after the kill | 342 ms |
| Every client answered again (write unavailability) | 347 ms (clients: 342, 345, 343, 347 ms) |
| Longest gap between two answered writes | 341 ms |
| Snapshots the lagging replica installed | 1 |
| Problems | none |

Each of the three known-bad runs in the same test was flagged with exactly its own
problems. The election takes most of the outage: 18 ms pass between the new leader's
line and the first answered write. A follower starts an election only after hearing
nothing from a leader for its randomized election timeout, 10 to 20 ticks (200 to 400 ms
here), so this number moves with the tick and that timeout more than with anything the
test measures.

## 2026-12-23: where Phase 1 stands, night

An AI tool did this night's work while I was away, and I have not reviewed it.

Merged into main since "where Phase 1 stands, evening", each after automated review
without my review: three replicas as processes (#16, part 4), snapshots and compaction
(#17, part 5), and the loopback-only rule while there is no TLS (#20).

GitHub Actions has started no job since about 01:50 UTC: every run ends at once with a
notice that recent account payments failed or the spending limit needs raising. So no
pull request can pass the merge gate's first item, and nothing else was merged.

Open, not merged:

- **#18, the commit-email check.** Its fourth and last review round found one
  should-fix item, fixed afterwards; under my rule of at most four rounds it stays open
  with that finding listed.
- **#19, the internal replica service as a .proto** under buf lint and breaking-change
  checks. Its third review round found no blocker or should-fix item, and its planted
  faults were all caught; it waits only for CI.
- **#21, the failure test** (draft): kill the leader under load, measure write
  unavailability, check no acknowledged assignment is lost, and check a lagging replica
  catches up from a snapshot. In the only saved run of the test itself (not one of its
  planted known-bad runs), writes were unavailable for 283 ms (from the kill to the end
  of the first write started after it that was acknowledged with a result), and no
  acknowledged assignment was lost. That is one run of three replica processes on one
  laptop, not a distribution, and nothing of it ran on AWS.
- **#22, the Porcupine check** (draft): contended histories from three replica
  processes, each killed and restarted in turn, with calls sent again on purpose,
  checked against a model of a vehicle.
- **#23, the TLA+ model** (draft): TLC on the assign protocol. It found two rules the
  gateway needs, which were questions for me (answered below): a ride request must not
  end while one of its tries is still open, and must not be tried in another Raft group
  while its try in the first group may still succeed, because a group knows only its own
  keys.

Each of #21, #22 and #23 had its four review rounds; the fourth found should-fix items
in each, which are listed in the pull requests, so under my rule they stay open.

The leak-scan exceptions I approved are in the local leak scan, not in the repo: each
by exact fingerprint, expiring on 2027-03-23, with a test that a real secret in the
same file is still caught.

Not started: the Phase 1 measurements. They need a switch to turn batching off in the
replica, which is a design change for me to approve first. The outline's section 2
targets still wait for my approval.

Added later on 2026-12-23, after I answered the night's questions: GitHub Actions runs
again, because the repository is now public. #18 was merged after a fifth automated
review of only its last fix, an exception to my four-round rule that I approved. #19 was
brought up to date with main; it passed CI, and its planted faults were run again on
that commit and all caught. Both were merged after automated review; I did not review
either. I decided that the Phase 1 checks are not the hand-written simulation harness
(recorded in lessons-learned), and I approved the switch to turn batching off. I made
the two gateway rules TLC found Phase 2 requirements. To meet them, when a try's outcome
is unknown, the gateway settles it in that group with a definitive step for the same
idempotency key (for example a committed abort) before it tries another group. Later
entries record what follows.

## 2026-12-23: a write waiting on a replica that installs a snapshot

An AI tool wrote this, and I have not reviewed it.

The failure test (PR #21) failed in CI's race job, and in the same way on my laptop
under `-race` with the test held to 2 CPUs: the lagging replica's write timed out again
and again. The cause is in `internal/raftnode`. A replica answers a proposal of its own
when it applies the proposal's entry. A follower that installs a snapshot from the
leader never applies the entries inside the snapshot one by one, so a proposal whose
entry is in it was never answered, and its caller waited until it gave up. Only a change
of leader or term ended such waits before. Under `-race`, the restarted replica of the
failure test kept falling behind the leader's compacted log and installing snapshots,
4 within 3 s of its restart in one run, so its writes kept ending at their deadlines.

### The fix

When a replica installs a snapshot, every proposal it still waits on gets the new error
`ErrCoveredBySnapshot`. (Raft hands no committed entries in the same batch as a
snapshot, so none of them could have been answered there.) Its outcome is unknown, as
with `ErrOutcomeUnknown`: the entry may be in the snapshot, or may come later, or never.
The caller sends the same command again: an assign or a complete with its idempotency
key gets the first result if there was one, and an update finds the first applied
(STALE_SEQ) if it was. The service sends the error as UNAVAILABLE, the code that says
to retry. It is a separate error from `ErrOutcomeUnknown` because that one means the
leader or the term changed. Over gRPC both are UNAVAILABLE with the error's text as the
message, so a client that counts leader changes must match the text of
`ErrOutcomeUnknown` and not only the code. A proposal waiting through an install that also changes the term gets the new
error; either says the outcome is unknown.

### How it is checked

`TestAProposalCoveredByASnapshotIsAnswered` holds back one follower: it still gets the
leader's heartbeats, so it keeps its leader and term, but no entries and no snapshots.
Two commands of its own, an update and an assign with an idempotency key, are forwarded
to the leader and committed by the other two replicas. After 100 more updates the
leader's latest snapshot is past both, and its log is compacted. Then the follower is
let go: it must install a snapshot, and both its waiting commands must get
`ErrCoveredBySnapshot` within 10 s. Sent again, the update must find the first applied
(STALE_SEQ), and the assign must get its first assignment back, marked as retried, with
the vehicle assigned once, by that key, on every replica. The test also fails if the
follower moved, or a command was answered, while it was held back. `TestErrorsMapToCodes`
checks the code the service sends. Known-bad inputs, each planted in a clean copy: no
answer on an install (the test's 10 s pass), the wrong error, no mapping (the service
sends INTERNAL), the hold that holds nothing back, an answer on every batch of a
replica that is not the leader and not only on an install, the install not counted,
updates that do not refuse a repeated sequence number, and an assign sent again whose
key is not looked up.

A risk the fix does not remove: a replica that keeps installing snapshots, as the
failure test's did under `-race` with 5 entries kept, now answers each write through it
at once as unknown, and a client that sends it again at once adds another entry to the
log. That is a fast retry instead of a long wait; why the replica keeps falling behind is
a matter of how many entries the leader keeps (5,000 by default).

## 2026-12-23: the Porcupine check

An AI tool wrote this, and I have not reviewed it.

The outline's linearizability check (section 7): "Porcupine on recorded histories", with
"a planted bug that skips the version check" as the known-bad input. It is
`TestContendedHistoryIsLinearizable` in `cmd/assignd/linear_test.go`, with the model in
`check/linear`. Porcupine is pinned at v1.3.1.

### The run

Three `assignd` processes on 127.0.0.1. Two vehicles are registered, and six riders,
three per vehicle, compete for them for about 9 s: each assigns at the version it last
saw, takes the version from a conflict and tries again with a new key, and completes
what it wins. After 1.5 s each replica in turn is killed (SIGKILL), restarted 1 s later,
and given 1.5 s before the next, so one of the kills is likely to hit the leader. Calls
in flight at a change of leader may be committed with no answer, and their retries are
answered as retries, which is what the model's retry rules are for. Some rounds also
send calls again on purpose: after every fourth round's assign, the same assign again,
which must come back marked as a retry; after every fourth round's complete, the same
complete again, and a complete with the token just used under a new key, which must be
refused as a stale token or a finished assignment. Every try of every call is recorded
with its start, end and result; a try that failed without a result is recorded as having
no result.

The run fails unless all of these hold: the history is linearizable; there was real
contention (at least 20 assignments and 20 conflicts); some try made after the first
kill could not reach its replica (UNAVAILABLE without the replica's own message; a
proposal the replica dropped is UNAVAILABLE too, but says so); the leader or the term
changed, as a client sees it: some try was answered by a running replica with "the
leader changed; the proposal's outcome is unknown" (a restarted follower that starts an
election changes the term too, so this shows a change, not that the leader was killed); at
least one answer was marked as a retry, and at least one complete was refused for a
stale token or a finished assignment; no NOT_FOUND came back; no rider stopped for lack
of an answer; and the run ended before a lease (30 s) could run out.

### The model

One vehicle, written from the outline's assign flow rather than from reading
`internal/assign`'s code; the same AI tool wrote both, so it is not an independent
reading of the outline:
whether it is registered, its version, whether it is assigned, its latest fencing token,
and the results of the idempotency keys that succeeded on it. An assign succeeds only on
an available vehicle at the version it names, raising the version and the token; a
complete succeeds only with the current token of an assigned vehicle, raising the
version; a key that succeeded returns its first result, marked as a retry. Histories are
split by vehicle.

### Tries with no result

A try with no result may have taken effect at any time after it started, or never. In
Porcupine it ends at the end of time, and each such try multiplies the orders it must
search. My first run had 347 of them; Porcupine did not finish in a minute, and the test
process reached 5 GB of memory. `linear.Merge` settles the tries that a later answer to
the same request accounts for (the same kind, vehicle, key, client, expected version and
token; a vehicle's registration tries by one client count as one request):

- The earlier tries are dropped. Dropping a try with no result can only make the check
  stricter: a history that is linearizable without it is linearizable with it, the try
  placed last, where it changes nothing checked.
- If the answer is a retried success (or STALE_SEQ for a registration) and the request
  had no success before, one of the dropped tries succeeded, between the first one's
  start and the answer's end. That success is put back as a call of its own over that
  time, and the answer stays as recorded, still checked as a retry.
- For CONFLICT, STALE_TOKEN and NOT_ACTIVE nothing is put back, and that is exact: no
  earlier try succeeded before the answer (it would have been a retried success), and
  in the model none can succeed after it, as long as the version it names is at most
  the vehicle's (versions only rise, and a refused token stays refused). An assign that
  names a version the vehicle has not reached yet, or a NOT_FOUND, would allow a later
  success, so dropping there could only cause a false failure, never hide one. The
  riders name only versions they were told, and the test fails on any NOT_FOUND.

Only tries never answered stay open. In three runs on the third review's answers
(about 2,700 calls each, 59 to 65 tries with no result), none were left after merging,
and 277 to 288 answers were retries, most of them the calls sent again on purpose; one
more run also counted 153 completes refused for a stale token or a finished assignment.
Before the calls sent again, the kills alone gave 1 to 5 retried answers a run. The
check itself took milliseconds, and the whole test process peaked at about 214 MB
(maximum resident set size from `/usr/bin/time -v`).

### Known-bad inputs

- The planted bug, run for real by the PR's fault run on its final commit (fault
  `version-check-skipped`, in a throwaway copy, never committed): in
  `internal/assign`, `if v.Status != Available || v.Version != c.ExpectedVersion {`
  becomes `if v.Status != Available {`, so an assign ignores the expected version.
  Porcupine must answer Illegal.
- Twelve hand-built illegal histories in `check/linear`'s tests, one per rule: a stale
  version accepted, two winners, an assigned vehicle assigned again, a token not raised,
  a conflict with no reason, a lost write, a retry with another result, a retry not
  marked, a key applied twice, a stale token accepted, a completed ride completed again,
  and a result from before the call that caused it.
- Merge must not hide a bad history: a retried success whose first try started after
  the vehicle was taken stays illegal.

### What it does not cover

- Leases are not modelled: a run must end before any lease runs out (30 s), and this
  one lasts about 9 s.
- Offline vehicles, renew, and assignment IDs are not modelled. The fencing token names
  an assignment of a vehicle as well.
- The run checks that the leader or the term changed, not that a kill caused it: a restarted
  replica can start an election and win it too. `assignd` on main logs no elections;
  the failure test, in its own pull request, adds those log lines and kills the leader
  on purpose.
- The `Merge` rule for refusals relies on the model's own rules, as noted above: if the
  real service let a refused key succeed later, the history would still be found
  illegal, because the model would refuse it at any point too.
- Keys are taken to belong to one vehicle, as this test uses them. The state machine
  keeps keys for the whole shard, so a history that reuses a key on another vehicle (as
  a gateway trying one candidate after another would) is outside this model.

### After the first review

The first review found that `Merge` assumed every try of a key carried the same
request, without checking it: a try at another expected version could have been folded
into a success it could not have made. Tries are now grouped by the whole request. The
answer of a settled request is kept as recorded instead of being rewritten, so its own
version and retry mark are still checked, and nothing is put back for a request that had
already succeeded. Registration now accepts STALE_SEQ, which an earlier try with no
result can cause. The riders are stopped in a cleanup when the test ends early, and a
Porcupine timeout is reported as a timeout.

### After the second review

The second review found that the single kill, of replica 1, often missed the leader:
the runs had no retried answers, so the retry rules were never tried on real data, and
the planted fault that stops marking retries was not caught. Each replica is now killed
and restarted in turn. It also asked for the planted bug to be run on the final commit
with the exact edit recorded (above). Smaller fixes: an illegal history is reported
before a lack of contention, and a failure to write the saved history fails the test.

### After the third review

The third review found the merge rules sound, and that the fault run on the second
review's commit still missed `retry-not-marked`: the kills in turn produce a few
retried answers, but an unmarked retry is illegal only if some rider saw the vehicle
taken between the first try's commit and the retried answer, and during a failover no
one gets an answer. So the riders now send some calls again on purpose (above): an
assign sent again after its success must be marked as a retry in every run. The same
calls give the history refusals for stale tokens and finished assignments, which before
came only from hand-built histories, and two planted faults now break the service's
idempotency lookup and its token check. Each planted fault now names the failure it
must cause ("not linearizable", for the faults in the service), so that a fault caught
for another reason is not counted. The test now fails if no try after the first kill
found its replica down (a first version, "no call failed", passed with the kills
removed, as the planted fault `kills-skipped` showed: tries also fail when a replica
drops a proposal, and before the replicas listen), if the run lasted as long as a
lease, on a NOT_FOUND, and when a rider stops early.

### After the fourth review

The fourth review found that nothing checked that the leader changed: the notes argued
it. A client can see it, because a proposal waiting on a running replica when the
leader or the term changes is answered "the leader changed; the proposal's outcome is
unknown", and the run now fails without one such answer after the first kill. A planted
fault in the replica, which leaves such proposals waiting until their deadline instead,
is caught by that. It found that invariant 6 had no illegal hand-built history of its
own: "a stale token accepted" is added, and the model fault that ignores tokens is now
aimed at it. And it asked that the retry and stale-token counts be required above zero,
that every planted fault name the failure it must cause, the hand-built ones and the
model's included, and that the NOT_ACTIVE rule get faults of its own (one in the model,
one in the service). Every planted fault now has to fail with its own message in each of
three separate runs, and a crash no longer counts as caught.

### After the fifth review

The fifth review found that the count checks came before the verdict: a planted fault
that Porcupine caught could stop the run on "0 calls answered as retries" or "no try
found a replica down" first, and so not fail for its own reason. The fault run on the
merge commit showed it, for four faults. The verdict now comes first, and the counts
after it. It also found that the leader-change check claimed too much: the answer it
counts comes when the leader or the term changes, and a restarted follower that starts
an election changes the term. The check and these notes now say "the leader or the
term".

## 2026-12-23: replica test ports below the ephemeral range

An AI tool wrote this, and I have not reviewed it.

Twice in one day, a replica test failed with "os: process already finished": a replica
had exited before the test killed it, about a second after it started. Once was in a
run of the Porcupine check that the AI tool made on my laptop with batching off
(`2026-12-23/lin-kills-after-258188d`), and once in CI's race job on pull request #29
(`TestThreeReplicas`). Neither run printed the replica's output, so the cause is not
shown. The likely one is the way the tests chose ports. `freeAddr` listened on port 0,
took the port the kernel gave, and closed it, for the replica to bind later. Port 0 is
served from the ephemeral range (32768 to 60999 on Linux by default), and outgoing
connections take their source ports from the same range. In the moment between the
close and the replica's bind, any connection on the machine, the tests' own gRPC
clients among them, can take that port; the replica then cannot listen, and exits at
once.

Now `freeAddr` picks a random port from 10,000 up to the start of the machine's
ephemeral range (read from `/proc/sys/net/ipv4/ip_local_port_range`), skipping any it
has handed out in this process and not yet taken back (it takes a port back when the
test that asked for it ends), checks that it can listen on it, and closes it. Below
the range, no outgoing connection takes a port, so only another listener can: some
other program on the machine binding that port in the moment between the check and the
replica's start (the ports of a group stay unbound from their choice until the replicas
bind them). On a
machine whose ephemeral range starts below 11,000, every replica test fails, on
purpose: the tests have no ports to use there, and a skipped test fails CI anyway. In
`TestThreeReplicas`, a kill sent to a replica that has already exited now fails with how
that replica exited and all it printed (in #29, the Porcupine check's kill prints the
replica's output), so if it happens again its cause is shown.

- `TestReplicaPortsAreBelowTheEphemeralRange`: 1,000 addresses from `freeAddr`, each
  port from 10,000 to just below the range, which the test reads itself (not through
  the function `freeAddr` uses), and no port twice.
- `TestReplicaPortsAreTakenBackWhenTheTestEnds`: a port asked for in a subtest is held
  while the subtest runs, and free again once it ends.
- Planted faults, each run three times from a clean clone, each run having to fail
  with the fault's message: `freeAddr` back on port 0, the range's end read in place
  of its start, the ports already handed out not skipped, and the ports never taken
  back. Their results are in the pull request's description.
- Not shown: that this was the cause of the two failures. If a replica exits early
  again, its output will say why.

## 2026-12-23: where Phase 1 stands, day

An AI tool did this day's work while I was away, and I have not reviewed it. The session
was planned for ten hours; it stopped after about five, at about 10:40 UTC, at the
tool's usage limit. The AI tool wrote this entry afterwards, in the next session.

Merged into main since "where Phase 1 stands, night", each after automated review
without my review: the night's notes (#24); a retry after the heal in the rejoin test
(#27); a fix to the replica, found by the failure test, so that a write waiting on a
replica that installs a snapshot is answered (#28); and the Porcupine check (#22). A
throwaway pull request (#26) showed that the commit-email check refuses a commit with
another address; it was closed unmerged, as planned.

Open, not merged, when the session stopped:

- **#25 (using less of GitHub Actions) and #30 (the replica's commit and snapshot
  metrics).** The fourth review round of each, the last my rule allows, found one
  should-fix item. Each was answered (#25 in a2dafc3, #30 in c8a594b), but no review had
  seen those answers.
- **#31 (replica test ports below the ephemeral range).** Its fourth round found no
  blocker or should-fix item; a lint fix for CI came after it, and no review had seen
  that fix.
- **#32, the assignment load generator.** Its first review found seven should-fix items;
  all were answered, and the second review had not finished when the session stopped. On
  commit 9a81869, 22 of its 25 planted faults were counted as caught. For each of the
  other 3, the test failed in all 3 of its runs, but with a message other than the one
  the fault expected, and those expected messages were the ones in error. Until they are
  corrected and the faults run again, the 3 don't count as caught.
- **#21, the failure test** (draft). In the run saved from commit 0b4c9f5, writes were
  unavailable for 347 ms after the leader was killed, and the new leader was elected
  after 324 ms. For each client, the test takes the time from the kill to the end of its
  first write that was started after the kill and answered with a result. Unavailable
  (347 ms) is the longest of these, the time until every client could write again. The
  shortest, the first answered write, was 342 ms. The election is the time from the kill
  to the new leader's first leadership line: the kill and the writes are timed by the
  test, and the line carries the time the replica wrote it, so the election time comes
  from two processes reading one machine's clock; the write times come from the test
  alone. The test's checks, including that no acknowledged assignment was lost, found no
  problem, and the lagging replica caught up from one snapshot. That is one run of three
  replica processes on one laptop, not a distribution, and nothing of it ran on AWS. On
  the CI runner the test fails: in one run there, by the test's own report in its CI
  log, 2,000 writes took 42.5 s, and a write's tries ended with "proposal dropped (no
  leader?)". That one run does not show why those writes took so long or why proposals
  were dropped. CI stayed red after two fix attempts, so it is not merged. I count that
  as a liveness problem to find before the test is sized to the machine.
- **#23, the TLA+ model** (draft), now with the settling step. I allowed it two review
  rounds beyond the usual four. The sixth and last found one should-fix item, still
  open: the notes' claim that "StaleClients changes nothing in the settling
  configurations" is not supported by a TLC run.
- **#29, batching with a switch to turn it off** (draft). My condition for merging it is
  that the failure test passes in both modes, which needs #21 on main.

Not done: the Phase 1 measurements. They need batching, the metrics and the load
generator on main first, since I measure only from main.

## 2026-12-23: the lagging-snapshot test's 101 commands

An AI tool wrote this, and I have not reviewed it.

On 2026-12-23 at 06:30 UTC, CI's race job failed
`TestLaggingReplicaCatchesUpFromASnapshot` on a change to the notes alone: "a replica
applied 101 commands, want 100" (`2026-12-23/flake-lagging`). The test, which took
0.98 s in that run, stops a follower, sends 100 updates, and checks that every replica
ends having applied exactly 100 commands. I asked for one thing to be ruled out before
anything else: a command applied twice.

The test can send a 101st command itself. Its updates went through `proposeRetrying`,
which sends the same update again when a try's outcome is unknown: when the try's 500 ms
(50 ticks) run out, or when the leader changes while it waits (`ErrOutcomeUnknown`). In
either case the first try can already be in the leader's log, and still be committed.
The try sent after it is then a second entry. The first is applied and updates the
vehicle. The second finds the seq already applied and is refused (`STALE_SEQ`), which
`proposeRetrying` accepts after an unknown outcome. The vehicle is right, and the log
holds 101 commands. From outside, the test cannot tell a first try in the log from one
that never got there: both end with the same error.

The state machine's own guard does not rule out a double apply: raftnode numbers the
commands it hands the machine itself, so an entry raftnode applied twice would reach the
machine as a new command, and be refused as `STALE_SEQ` in the same way. What rules it
out, in a reproduction, is a log of each apply. The AI tool ran this on my laptop, on
main with a diagnostic patch that was never committed. The patch made one log sync,
before the 51st update, take 700 ms longer, and logged every try of that update, and
every apply of it with its Raft entry. Under the race detector, in 20 runs
(`2026-12-23/flake101-mechanism2-20261223T1746Z`), the update's first try ran out of time
every time, and no try ended with `ErrOutcomeUnknown` (a leader change). In 15 runs the
try sent again was refused, the update was in two Raft entries on both running replicas,
and both replicas applied 101 commands. In the other 5 it was answered `OK`, the update
was in one entry, and they applied 100. No replica applied the same entry twice in any
run. An earlier set of 10 runs without the race detector, and without the entry log, gave
both outcomes: 2 applied 101 commands and 8 applied 100
(`2026-12-23/flake101-mechanism-20261223T1740Z`).

What happened on CI is inferred, not shown: the failed run printed nothing else. Only the
time-out path is reproduced, and a 500 ms wait fits in that run's 0.98 s only just. (A run
here took 1.23 to 1.35 s, its 700 ms stall included; runs without the stall were not
timed.) The leader-change path needs no 500 ms wait, only an election. Either way, by
inference, the 101st command is the test's own retry, and the fix below covers both
paths. The failure did not come back on my laptop without the stall: the test passed 100
times under the race detector on two CPUs shared with four busy loops
(`flake101-load1-20261223T1731Z`), and 200 times on one CPU shared with six
(`flake101-load2-20261223T1733Z`). Those runs had the diagnostic patch, which adds a
little work to every apply.

The fix is in the test, and the check stays as it is. `lagBehindASnapshot`, which both
lagging-snapshot tests use, now sends each update once through `c.propose`, as
`TestReplicasAgree` does for its exact count. That helper sends again only an update
Raft dropped, which leaves no entry. Any other error, a time-out or a leader change
included, fails the test there with its reason. So the count of 100 is exact. The tests
are stricter than before. A leader change while an update waits, or a try that takes 5 s,
now fails them, where it was absorbed before. (A leader change between two updates does
not: the old leader forwards the next one.) Such a failure says what happened, instead of
showing up later as a 101st command. On the branch itself, from a clean copy, the two
lagging-snapshot tests and the new test each passed 100 times under the race detector on
one CPU shared with six busy loops (`2026-12-23/lagcount-load-b64070f-20261223T1748Z`).
That run was before the last changes to the new test, which end the wait early when the
first try ends, give the try its own 30 s deadline (it used to end after the cluster's
`ProposeTimeout`), check the leader, term and applied count before the try is given up
instead of after, and change comments. They leave the lagging-snapshot tests as they
were. The pull request's description gives the same load run on the final commit.

- `TestAnUpdateSentAgainWhileInFlightIsAppliedOnce` pins the mechanism without timing.
  While it drops the followers' acknowledgements of appends (their heartbeats keep the
  leader in place), it proposes an update and gives the try up once the leader waits on
  it. A replica waits on a proposal once Raft took it, which on the leader means into its
  log, and the test then checks that the leader, the term and the applied count did not
  move. Then the acknowledgements flow again and the same update is sent again. It must
  be refused as `STALE_SEQ`, the replicas must apply exactly two commands more, and the
  vehicle must be held as updated once.
- Planted faults, each run three times from a clean clone, each run having to fail with
  the fault's message: the machine taking an update whose seq is not above the last (the
  update sent again applied twice); the machine changing a vehicle while it refuses a
  stale update; one command more in the lagging replica's log than the 100 updates;
  raftnode applying each committed entry a second time, as the next command; the
  lagging tests' updates all naming the same vehicle (the second refused); the hold
  dropping nothing, so the try commits; a given-up try answered as an unknown outcome
  instead of canceled; the hold dropping the heartbeats' answers too, with a wait of 60
  ticks before the check, so the leader steps down; the leader never reporting the try
  as waiting; the first update refused; and the count before the try read before the
  first update, so the applied count moves while held. Their results are in the pull
  request's description.
- The same retry can make other tests' exact checks wrong. The tests that use
  `proposeRetrying` are `TestReplicasAgreeOverABadNetwork`, `TestMessagesFollowTheLog`,
  `TestCutOffLeaderStepsDown`, `TestAProposalCoveredByASnapshotIsAnswered`,
  `TestTooLargeStateIsNotSnapshotted`, and the lagging-snapshot test for its last update.
  After their retries, the first five check the commands applied only as lower bounds
  (`settle`). The one exact check among them, in
  `TestAProposalCoveredByASnapshotIsAnswered`, is on the replica held back, which applies
  nothing while the retries run. The lagging-snapshot test's last check is a lower bound
  too (`settle(101)`). `proposeRetrying` stays in those tests.
  The exact counts are in `TestReplicasAgree` (40, through `c.propose`), the
  lagging-snapshot test (100) and the new test.

## 2026-12-23: an assignment load generator

An AI tool wrote this, and I have not reviewed it.

Phase 1 measures assignments per second, commit latency and snapshot time. `cmd/assignload`
sends the assignments, open loop, as `cmd/loadgen` sends updates and queries: the same
schedules (evenly spaced or Poisson, from a seed), the same dispatcher, recorder and
validity rules, latency from each request's scheduled time, and the same HDR log.

- Before the run it registers `-vehicles` vehicles (2,000 by default) as available, each
  retried until answered, each try with the next seq: an update retried with the same seq
  after the first was applied would be answered `STALE_SEQ`. Every vehicle, rider and key
  carries the run's ID, so that runs against the same group don't meet; a vehicle that
  already exists stops the run.
- Each scheduled request is one ride: an `Assign` of a free vehicle, at the version the
  generator last saw it at, to a new rider with a new idempotency key. Once it is
  answered OK, the ride is completed at once in the background (`Complete`, with its own
  key, retried with that key if the outcome is unknown), and the vehicle is free again at
  the version the complete answered with. A vehicle is in at most one ride at a time.
- Only the assign is measured. The completes are counted, with their rate in the
  measured window next to the assigns'; their server time is in the server's metrics, by
  method. Each ride is two commands to the group, and the completes are not bounded by
  `-max-in-flight`: they compete with the assigns, so the assign rate is half the
  command rate, and the server's commit time covers both. Each result says so in its
  `notes`.
- An assign that finds every vehicle in a ride is not sent and fails as
  `FailedPrecondition`; an assign refused (for example `CONFLICT`) fails as `Aborted`. A
  vehicle whose assign or complete failed or was refused leaves the free ones for good:
  its state is no longer what the generator knows.
- A run is valid only if the generator sent at least 99% of its schedule in the measured
  window, every measured assign was answered OK, no assign found every vehicle in a ride,
  every ride was completed, and every vehicle was free at the end. With `-metrics`, the
  replica's Raft term and whether it leads must also be the same at both ends of the
  window: a change means an election, and the run measured a failover, not the steady
  state. A gauge served at one end only, or read as NaN, makes that check incomplete,
  and the run invalid. A server that serves neither gauge leaves the check undone: the
  run can still be valid, and the result says so in `raft_checks` ("not served"). No
  `assignd` serves them yet (see below), so until then a valid run has had no election
  check.
- The server is read from the end of the warm-up to after the run's drain and its
  completes, so its window ends later than the generator's: an election just after the
  schedule's end still makes the run invalid. The result gives both read times.

`internal/loadgen`'s reader of the server's metrics now also reads, when served,
histograms without labels (`geodispatch_commit_duration_seconds` and
`geodispatch_snapshot_duration_seconds`) for the window, and gauges at both ends
(`geodispatch_raft_is_leader`, `geodispatch_raft_term`, `geodispatch_snapshot_bytes`);
each time gains its mean. `assignd` serves none of these on main yet: the measures are in
pull request #30, and the Raft gauges are to follow it. Until then a run against `assignd`
gives the generator's numbers only.

### How it is checked

- `TestRidesKeepEachVehicleInOneRide`: 400 rides on 4 vehicles, against a fake service
  that follows the API's description (not the service's code): seqs, versions, tokens,
  the vehicles' rides, and each key's first result replayed with `retried` set. It
  refuses an assign that expects another version or finds the vehicle in a ride. Every
  ride must be completed with no failure, all 4 vehicles free at the end, and all 800
  keys new. The fake holds the completes until an assign has found every vehicle in a
  ride, so that wait happens however the senders are scheduled.
- `TestRidesWithoutAFreeVehicle`, `TestRidesCountFailures` and `TestSetUpVehicles`: the
  assign not sent, each kind of failure counted with its vehicle kept out, an update
  retried after `Unavailable`, and a vehicle left from another run refused.
- `TestSetUpVehiclesAfterALostReply` and `TestRidesRetryACompleteWithItsKey`: an update
  or a complete applied whose answer was lost. The update is retried with the next seq;
  the complete with the same key, and the vehicle comes back at the version the replayed
  result gives, so its next assign is accepted. The second test also counts the completes
  only inside the window asked for, at both bounds (`CompletedBetween`), with the time
  between the two rides taken after the clock has moved past the first complete.
- `TestWatchServerReadsOtherHistogramsAndGauges`, `TestRaftChecks` and
  `TestWatchServerWithoutOtherMeasures`: only the window counted, with means; gauges at
  both ends; a new term alone and a lost leadership alone, each a problem with its own
  message; a term that reads NaN at the end (a stopped replica's) left out, and the
  check incomplete; and a server without these, such as `indexd`, reporting none of
  them, with the check "not served".
- `TestCheckRefusesBadSettings` and `TestInvalidBecause`: the settings a run can't use,
  and each reason a run is invalid, alone.
- `TestCompletesInWindow`: the completes counted from the end of the warm-up to the end
  of the run, and their rate over that window.
- Planted faults, each run three times from a clean clone, each run having to fail with
  the fault's message: listed with their results in the pull request's description.
- A short run by the AI tool against three local `assignd` replicas on the loopback
  address, from an uncommitted build, without `-metrics`: 100 assigns/s for 15 s, all
  1,500 rides completed, valid by the generator's rules only (no server times, no
  election check). It shows the parts work together, nothing more. The measurements
  themselves are made from committed builds and saved as evidence.

## 2026-12-23: what a replica that loses its leader shows

An AI tool wrote this, and I have not reviewed it.

On CI, the failure test failed with the lagging replica's write dropped 164 times in
20 s, "proposal dropped (no leader?)", after it had installed its snapshot. Raft drops
a proposal on a replica that knows no leader: one that is a candidate, or a
pre-candidate, or that has not yet heard from a leader in its term. So for 20 s the
lagging replica did not hear from the leader, and the run printed nothing to say why. I
decided that this is a liveness problem first, and asked for the runner to show it:
term and leader changes, elections, dropped proposals with their reasons, and log sync
times. Before anything else is changed, the test has to show them.

The replica already logs each term, each new leader, and each leader that stops being
one. It now also logs:

- a log write and sync (one Ready's) that took longer than a tick;
- a gap of more than two ticks between two ticks, which means Raft's clock fell behind:
  the loop was busy, or the machine was, and the election timeout and the heartbeats
  are counted in ticks;
- a proposal Raft dropped, with the replica's state, the leader it knows and its term.

Each kind is logged at most once a second, and a later line says how many it left out
and the longest of them, so a replica that is starved does not also flood its output.
`assignd -raft-log` adds etcd Raft's own log, each line prefixed `raft <id>:`, which
names every election, vote and pre-vote, and why a proposal was dropped. It is off by
default. The failure test starts its replicas with it, and when it fails it prints the
last 400 lines each replica wrote since its last start.

- `TestSlowSyncsAndLateTicksAreLogged`: with every log sync 5 ticks slower for 2.5 s of
  updates, each replica logs both kinds, at most once a second (the first, then one a
  second), and some line says how many it left out.
- `TestADroppedProposalIsLogged`: a leader left alone steps down (CheckQuorum); 20
  proposals on it are dropped, and give one line (two at most) naming its state,
  leader 0, and its term.
- `TestRaftLogIsWrittenOnlyWhenAsked`: the replica started with `-raft-log` writes
  Raft's own lines and status lines, and the two without it do not. A status line must
  show the link to the leader up (READY) with messages both ways, and both links if that
  replica leads. A follower sends nothing to the other follower outside an election, so
  the first version, which wanted both links used whoever led, failed once in a local
  run under the race detector. It did not print the line it saw, so the reason is
  inferred: another replica won the election. The test now prints the last status line
  when it fails.
- Planted faults, each run three times from a clean clone, are in the pull request's
  description.

The next CI failure, on this branch (GitHub Actions run 51401152202, under the race
detector), printed these lines. What follows is what they show; the cause, found with
the status lines of the run after it, is in "The cause" below.

- On every replica, the late-tick lines gave gaps of 200 to 680 ms between ticks
  through most of the run, against a 20 ms tick (each line is one gap, with the longest
  of those it left out, so they show that such gaps kept coming, not every gap), and the leader's syncs took up to 52 ms. Raft counts its election timeout and
  heartbeats in ticks, so a starved replica's clock slows down with it.
- The lagging replica restarted, installed a snapshot (its sync took 167 ms, and its
  loop then had a 2.36 s gap between two ticks), and 13 s later installed a second one:
  it had fallen behind the leader's compacted log again. In between, its write kept
  ending with an unknown outcome, 143 times.
- From 0.36 s after the second install until the test gave up, 7 s later, it was a
  pre-candidate, asking for pre-votes every 360 ms, and dropped every proposal. Neither
  other replica logged one of those pre-votes. 17 s earlier, just after its restart,
  both had logged each pre-vote it sent ("ignored MsgPreVote ... lease is not expired"),
  so they log one when it arrives. It heard nothing from the leader either. And neither
  other replica logged anything at all from about a second before the second install
  on: not even a late tick, though each had logged one about every second until then.
- So either the links to and from the lagging replica stopped carrying messages, or the
  other two replicas stopped, or they became idle and their ticks came on time. These
  lines can't tell which.
- They also showed a fault in the new lines: the dropped-proposal line printed the term
  as an address, because the hard state's fields are pointers (proto2). It now prints
  the term, and the test checks it against the replica's.

To tell those apart, `-raft-log` now also makes each replica log a status line once a
second: its leader, term, commit and applied index and its proposals waiting, or that
its loop did not answer within a second; the messages waiting for its loop and those
dropped for want of room; and, for each peer, the messages received from it, the gRPC
connection's state, and the messages queued for it, dropped from a full queue and sent,
with the streams that broke. The failure test reports these lines, and Raft's lines on
the votes each replica was asked for and how it answered, and now keeps the last 400
such lines of each replica rather than the first 200, since a failure is at the end.

- `TestStatusLine`: the line's format, with and without an answer from the loop.
- `TestGRPCTransportReportsItsLinks` and `TestGRPCTransportSendNeverBlocks`: a link up
  and carrying what was sent, then broken once the peer is gone; a peer that can't be
  reached, with what did not fit in the queue counted as lost.
- `TestAStuckLoopIsReported`: a replica whose loop is held in a 2 s sync does not
  answer a status read within 200 ms, and of 5,000 messages handed to it, what did not
  fit counts as dropped.


### The cause: the test's own limit killed two replicas

The next run with the status lines (GitHub Actions run 51410154257, on a707793) failed
differently: when the failure test went to kill the third replica, it had already
exited ("os: process already finished"). Its last status line, 0.9 s before it went
silent, showed it healthy: following leader 2 at term 2, commit rising, both links
READY. It went silent 59.9 s after it started. The test helper starts each replica with
a one-minute timeout (`exec.CommandContext`), which kills the process at the minute,
and this run took 62 s under the race detector, 40 s of it waiting with the lagging
replica stopped until 2,004 writes were answered.

The failure before (run 51401152202) fits the same cause. The two replicas that never
restarted started at the same moment; their last lines came 0.9 s and 0.1 s before the
minute was up, and nothing after. The lagging replica had restarted later, so it
outlived them. Everything listed above follows: alone, it was a pre-candidate for good, its pre-votes reached no one, and
it dropped every proposal. This is inferred from the timing, which matches to the
second; that run had no status lines.

So these two failures were not a liveness failure of the replicas. In run 51410154257
the term stayed 2 and the leader stayed 2 until the kill. Neither run shows a leader
change caused by slow syncs, so I changed no Raft timeout and added no retry. The AI tool
read both CI logs and took the timings above from them.

What stays open: the counts in a status line are totals since the process started. The
leader's 807 broken streams to the lagging replica fit the 40 s it was down, with a new
try every 50 ms, and the 183 messages dropped from that link's full queue fit the same
time. But every replica's loop fell behind its 20 ms tick by hundreds of milliseconds
again and again, the lagging replica's loop stopped for 2.36 s after an install, and the
leader's inbox held up to 1,475 of its 4,096 places. If an inbox fills, `Step` drops
messages, heartbeat answers among them, and with CheckQuorum a leader that hears from
no majority steps down. Neither run shows that happening, and I have not explained the
stalls. They are the next thing to look at if the failure test fails on the runner
again, and the status lines now give each replica's inbox each second to see it.

The fix is in the test helper. A replica may now run for 5 minutes, longer than any
test takes. A replica process killed by that limit fails the test in its cleanup,
saying so and how long it ran, whatever else failed first and even if the replica was
started again since; and a kill that finds it already gone says so too. Every kill in
the replica tests now says how the replica had ended, if it had.

The review of these changes found that the report lost the killed leader's account
before the kill: each start of a replica began a new output, and the report read only
the last. It now covers every start, each line labelled with its start. A status read
of a replica whose loop is stuck gives up while handing the request over; the second
wait, for the answer, could never time out, since a loop that takes the request answers
at once, so it is gone.

- `TestAReplicaPastItsLimitIsRecorded`: a replica given a 2 s limit is killed within
  15 s, the kill is recorded as the limit's with how long the process ran, and a failed
  kill would say so.
- `TestTheReportCoversEveryStart`: the report has the reported lines of each start, the
  last 400 of each, in order.
