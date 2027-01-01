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

