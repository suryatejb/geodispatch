# GeoDispatch: project outline

**A sharded, Raft-replicated, real-time dispatch service in Go.**
It answers two questions in milliseconds: *which available vehicles are nearest to
this point?* and *assign one of them to this rider, exactly once.*

GeoDispatch works with [GeoPulse](https://github.com/suryatejb/geopulse). GeoPulse is
the asynchronous write and analytics path (ingest, store, analyse). GeoDispatch is the
low-latency online path that serves decisions from the same live data.

---

## 1. Why this project exists

| Gap in GeoPulse | How GeoDispatch closes it |
|---|---|
| Off-the-shelf systems were assembled, not built | Core serving, sharding, replication and coordination code written by hand, in Go |
| Python and YAML only | Go services, gRPC, profiling with pprof |
| Sharded by vehicle ID, never rebalanced | Live splitting and moving of hot shards under load |
| Exactly-once *storage* only | Exactly-once *decisions* (no vehicle assigned twice) under failover |
| Reads were trivial (Redis lookups) | Fan-out spatial queries with p99 and p99.9 targets |
| One Availability Zone, pod-level failure tests | Three AZs; node, AZ, partition, slow-node and rolling-upgrade tests |
| Correctness shown by counting rows | A TLA+ model, linearizability checking and deterministic simulation |

---

## 2. Goals, targets and non-goals

### Targets (revised after Phase 0 measurements)

Numbers are written down before measuring, and revised honestly after Phase 0. The
revision below was proposed from the Phase 0 baseline (see the
[engineering notes](notes/2026-12-22-the-baseline-results.md#proposed-revised-targets)),
and I approved it on 2027-01-01. Phase 0's own targets were 10,000 updates/s, and a nearest-k
p99 under 20 ms and p99.9 under 50 ms at 2,000 queries/s, measured open-loop.

| Area | Target |
|---|---|
| Location updates | 10,000 vehicles × 1 update/s = 10,000 updates/s (matches GeoPulse), and the index tier keeps up with 100,000 updates/s |
| Nearest-k query | p99 under 10 ms, p99.9 under 25 ms at 2,000 queries/s, end to end through the gateway, measured open-loop |
| Assignment | 500 assignments/s; **zero double assignments** under every fault test |
| Leader failover | Affected shard writable again within 2 s |
| AZ loss | Service continues; no acknowledged assignment lost |
| Live shard split | Zero failed requests during a split under load |
| Rolling upgrade | Zero failed requests while nodes are upgraded one at a time |

### Non-goals

- Real routing, ETAs or pricing. Distance is straight-line; matching is "nearest available".
- A production rider app or UI beyond a small debug page.
- Multi-region (a stretch goal only).
- Writing Raft from scratch (a library is used; see D2), so effort goes to sharding,
  coordination and testing.

### Scope

- **Core project: Phases 0–4.** Single node, one Raft group, sharding, exactly-once
  under contention, deterministic simulation. This is a complete project on its own.
- **Extensions: Phases 5–9.** Live rebalancing, tail latency, rolling upgrades, AWS
  across three AZs, GeoPulse integration.

---

## 3. Architecture

```mermaid
flowchart LR
    LG["Open-loop load generator (rush hour, Zipf hot spots)"] --> GW["Gateway (gRPC)"]
    GP["GeoPulse pings topic (optional) or replay file"] --> ING["Location ingester"]
    LG --> ING
    ING --> IDX["Index tier: shards by H3 parent cell"]
    GW -->|nearest-k| IDX
    GW -->|assign| ASG["Assignment tier: Raft groups by vehicle-ID range"]
    CP["Control plane (Raft): shard maps, placement, splits"] --> IDX
    CP --> ASG
    GW -. caches shard maps .-> CP
```

### Two tiers, two sharding schemes (the central design idea)

1. **Index tier (soft state, sharded by space).** Each shard owns a set of coarse H3
   parent cells and keeps an in-memory index of vehicles at a fine H3 resolution. It is
   *derived* data: updates are idempotent, last-writer-wins by each vehicle's sequence
   number, and a replica can be rebuilt from the update stream. It needs replicas, not
   consensus, and it absorbs the spatial hot spots.
2. **Assignment tier (source of truth, sharded by vehicle ID).** Each range of vehicle
   IDs is a Raft group (3 replicas, one per AZ). It holds each vehicle's status
   (`available`, `assigned`, `offline`), a version number and the current assignment.
   All assignments are conditional writes committed through Raft.
3. **Control plane.** A small Raft group storing both shard maps, deciding placement
   across AZs, and coordinating splits and moves. Clients cache the maps and are
   redirected when a cached map is stale.

The index answers *"who might be nearby?"* quickly but may be slightly out of date. The
assignment tier answers *"is this vehicle still free?"* correctly. The gateway combines
them: it fetches candidates from the index, then tries to assign them in distance order
until a conditional write succeeds.

### Components

| Component | Responsibility |
|---|---|
| Gateway | Public API, deadlines, retries, idempotency keys, hedged reads, admission control |
| Location ingester | Reads updates (own generator, GeoPulse Kafka, or replay), with backpressure; routes to index shards and to the assignment tier for status |
| Index shard server | H3 index, k-ring search, replica sync, split and handoff |
| Assignment shard server | Raft state machine for vehicle status and assignments, snapshots, leases, fencing |
| Control plane | Shard maps, placement, split and move orchestration, membership changes |
| Client library | Shard-map cache, routing, redirect handling |
| Load generator | Open-loop schedule, fleet movement, rider requests, Zipf demand, rush-hour profile |
| Simulator (`sim/`) | Deterministic, single-process run of all components (Phase 4) |

---

## 4. Data model

- **Location update:** `vehicle_id, seq, lat, lng, speed, status_hint, event_time`
  (compatible with GeoPulse's ping).
- **Index entry:** `vehicle_id → (fine_cell, lat, lng, seq, updated_at)`, plus
  `fine_cell → set(vehicle_id)`.
- **Vehicle record (assignment tier):** `vehicle_id, status, version, assignment_id,
  lease_expiry, last_seq`.
- **Assignment:** `assignment_id, idempotency_key, rider_id, vehicle_id, fencing_token,
  created_at, state`.
- **Shard maps:** index map `parent_cell → shard`; assignment map
  `vehicle_id range → Raft group`. Both versioned with an epoch.
- **Snapshots:** the assignment state machine is snapshotted with a format version, so
  an upgraded node can read an older snapshot.

---

## 5. Core flows

1. **Location update.** The ingester routes the update to the index shard that owns the
   vehicle's parent cell; the shard ignores it if `seq` is not newer. When a vehicle
   crosses a shard boundary it is inserted in the new shard and removed from the old;
   queries deduplicate by `vehicle_id`, keeping the highest `seq`.
2. **Nearest-k query.** The gateway computes the H3 k-ring around the point, finds the
   owning shards, fans out in parallel with a deadline, merges results and widens the
   ring if too few vehicles are found.
3. **Assign.** The gateway takes candidates in distance order and sends
   `assign(vehicle_id, expected_version, rider_id, idempotency_key)` to the vehicle's
   Raft group. The write commits only if the vehicle is `available` at that version. A
   retry with the same idempotency key returns the original result instead of creating a
   second assignment. On a conflict, the next candidate is tried. Every success returns a
   **fencing token**, so any later action from a stale leader or client is rejected.
4. **Split or move.** The control plane picks a hot index shard (or a large Raft range),
   creates the new shard, copies state, catches up from the update stream, switches
   ownership atomically with a new map epoch, and drains the old shard. Requests with an
   old epoch are redirected.

---

## 6. Key design decisions (alternatives and trade-offs, documented)

| # | Decision | Alternatives | Why |
|---|---|---|---|
| D1 | Two tiers: soft spatial index plus Raft assignment tier | One tier; Redis GEO | Separates fast-but-stale from correct; each tier scales on its own axis |
| D2 | etcd's Raft library | hashicorp/raft; own Raft | A pure state machine with no built-in I/O, which makes deterministic simulation possible |
| D3 | Shard the index by H3 parent cell | Geohash; quadtree; S2 | Near-equal-area cells, simple neighbour rings, same tool as GeoPulse |
| D4 | Conditional writes, idempotency keys and fencing tokens | Two-phase commit; distributed locks | One vehicle, one Raft group: no cross-shard transaction needed |
| D5 | Cached shard maps with epochs and redirects | Look up the map on every request; a proxy tier | No extra hop; staleness is safe because shards reject old epochs |
| D6 | Hedged requests only for reads | Hedge everything | Hedging a write risks duplicate side effects |
| D7 | Three AZs | Add AZs later | Fixes GeoPulse's biggest limit; cross-AZ latency is measured, not assumed |
| D8 | Go | Rust | Familiar language; mature Raft library; pprof, race detector and fuzzing built in. GC pauses are measured against p99.9 |
| D9 | Open-loop load generation with HdrHistogram | Closed-loop tools | Closed loops hide tail latency (coordinated omission) |

### Assumptions, written down

- **Clocks:** leases assume a bounded clock skew (stated as a number) and use monotonic
  time. Safety does not depend on clocks: fencing tokens reject stale actors even if a
  lease is wrong.
- **Failures:** crash-stop and network faults are in scope; Byzantine faults are not.
- **H3 in pure Go:** `h3-go` is pure Go from v4.6.0, so nothing needs cgo, and CI fails
  if a dependency with cgo comes back. The spatial maths is pure computation, so it does
  not affect simulation determinism.

---

## 7. Correctness: invariants and how each is checked

**Invariants**

1. A vehicle has at most one active assignment, at all times, under all faults.
2. An acknowledged assignment is never lost.
3. A retried request with the same idempotency key never creates a second assignment.
4. Each vehicle's applied `seq` never goes backwards on any replica.
5. A split or move loses no acknowledged update and creates no duplicates in query results.
6. A request with a stale fencing token or map epoch never changes state.

**Checks** (every check first gets a known-bad input that must fail)

| Check | Tool | Known-bad input it must catch |
|---|---|---|
| Specification | TLA+ model of the assign protocol, checked with TLC | A version of the protocol without the version check |
| Unit and property tests | Go `testing`, `rapid` | Out-of-order `seq`, duplicate updates |
| Fuzzing | Go's built-in fuzzer | Malformed updates and commands |
| Race detection | `go test -race` | A planted unsynchronised map access |
| Linearizability of assignments | Porcupine on recorded histories | A planted bug that skips the version check |
| Deterministic simulation | Own harness (`sim/`) | A planted race in split handoff |
| Real-cluster faults | toxiproxy locally, Chaos Mesh on Kubernetes | A test where the fault never actually fired |

A Jepsen-style report records each fault campaign: faults injected, histories checked,
what was found, and what it does not prove.

---

## 8. Build phases

Each phase adds one piece, measures it, and runs a failure test.

### Core project

**Phase 0: skeleton and baseline**
- **Build:** Go module, gRPC API defined in protobuf (`buf` lint and breaking-change
  checks), a single process with an in-memory H3 index, an open-loop load generator
  with rush-hour and Zipf demand, and CI.
- **Measure:** single-node update throughput, nearest-k latency at different `k`.
- **Failure test:** malformed and out-of-order updates are rejected and counted.
- **Done when:** baseline numbers are recorded and the section 2 targets revised.

**Phase 1: one replicated assignment shard**
- **Build:** one Raft group (3 replicas) with a write-ahead log and fsync, snapshots and
  log compaction, conditional assign with idempotency keys.
- **Measure:** commit latency with and without batching; assignments/s; snapshot time.
- **Failure test:** kill the leader under load; measure write unavailability; check no
  acknowledged assignment is lost; a lagging replica catches up from a snapshot.

**Phase 2: sharding both tiers**
- **Build:** static shard maps, client routing with cached maps and epochs, fan-out
  nearest-k across shards.
- **Measure:** p50, p99 and p99.9 versus fan-out width and `k`.
- **Failure test:** clients with deliberately stale maps are redirected, never given
  wrong answers.

**Phase 3: exactly-once assignment under contention**
- **Build:** the full assign flow, fencing tokens, leases for `assigned` → `offline`,
  and the TLA+ model of the protocol.
- **Measure:** conflict rate and retries per assignment at hot spots.
- **Failure test:** many riders compete for few vehicles while leaders fail over and
  clients retry; Porcupine verifies the history; the planted bug must be caught, and
  TLC must find the planted protocol flaw.

**Phase 4: deterministic simulation harness**
- **Build:** all nodes in one process with a simulated clock, network and disk; seeded
  random faults (drops, delays, reordering, crashes, fsync loss).
- **Measure:** seeds run per hour; bugs found, each replayable from its seed.
- **Failure test:** the planted split-handoff race is found within N seeds.
- **Done when:** thousands of seeds run in CI on every push.

### Extensions

**Phase 5: live rebalancing**
- **Build:** hot index-shard splits and Raft range moves (membership changes),
  orchestrated by the control plane.
- **Measure:** failed requests during a split (target 0), the latency blip, time to split.
- **Failure test:** crash the source shard, target shard and control plane mid-split,
  one at a time; the invariants hold.

**Phase 6: tail latency, overload and performance engineering**
- **Build:** deadlines passed between services, hedged reads, admission control, load
  shedding by priority.
- **Measure:** p99 and p99.9 at 1×, 2× and 5× target load; goodput under overload; GC
  pause impact on p99.9.
- **Optimise:** one documented optimisation from pprof evidence (allocations or lock
  contention), with Go benchmarks before and after.
- **Failure test:** a *slow* node (gray failure), not a dead one; hedging should hide it.

**Phase 7: rolling upgrades and API evolution**
- **Build:** a new protobuf field and a new snapshot format version, released one node
  at a time.
- **Measure:** failed requests during the upgrade (target 0).
- **Failure test:** old and new versions run together under load; an old client works
  against new servers; an upgraded node reads an older snapshot.

**Phase 8: AWS across three AZs**
- **Build:** EKS with Terraform, replicas spread across three AZs with topology rules,
  create-and-destroy sessions as in GeoPulse.
- **Measure:** the cost of cross-AZ latency on commits; the full load ladder up to target.
- **Failure test:** take one AZ out (block its subnets); the service continues and the
  invariants hold.

**Phase 9: GeoPulse integration**
- **Build:** the ingester reads GeoPulse's live pings topic, or a recorded replay.
- **Measure:** freshness from ping event time to visibility in the index, at p99.
- **Failure test:** restart the consumer and replay a day; `seq` makes it idempotent;
  results match a run without the restart.

---

## 9. Observability

- RED metrics (rate, errors, duration) per API and per shard, as histograms.
- Raft: commit latency, leader changes, log size, snapshot and compaction times.
- Rebalancing: split duration, redirects per second, map epoch per client.
- Freshness: update age in the index.
- Tracing across gateway → index → assignment with OpenTelemetry.
- One Grafana dashboard per phase's headline number.

---

## 10. Languages and tools

| Area | Tools |
|---|---|
| Language | Go |
| API | gRPC, Protocol Buffers, `buf` |
| Consensus | etcd's Raft library (`go.etcd.io/raft/v3`) |
| Log and snapshot storage | etcd's WAL package or Pebble |
| Spatial index | H3 (`h3-go`) |
| Correctness | race detector, `rapid`, Go fuzzing, Porcupine, TLA+ with TLC |
| Faults | toxiproxy, Chaos Mesh |
| Performance | pprof, Go benchmarks, HdrHistogram, own open-loop load generator |
| Observability | OpenTelemetry, Prometheus, Grafana |
| Infrastructure | Kubernetes (kind, EKS), Helm, Terraform |
| CI | GitHub Actions, golangci-lint |

---

## 11. Repository layout

```
geodispatch/
  api/            protobuf definitions
  cmd/            gateway, ingester, indexd, assignd, controld, loadgen
  internal/       index, assign, raftnode, shardmap, client, hedging
  sim/            deterministic simulation harness and fault injectors
  check/          Porcupine models and history recorders
  spec/           TLA+ model and TLC configuration
  deploy/         kind configs, Helm charts, Terraform (EKS, 3 AZs)
  bench/          load profiles, result files, plotting scripts
  docs/           results, engineering notes, lessons learned, decisions, fault report, images
```

---

## 12. Documentation (same practice as GeoPulse)

Every result comes from real, saved output. Nothing is quoted unless its output was
saved.

| File | What it holds |
|---|---|
| `README.md` | For a reader who glances: one-line pitch, tech stack, CI badge, 4–5 highlights with where each ran, one image, architecture, a results table, limitations, links |
| `docs/results.md` | One section per phase: what was built, how it was measured, the numbers, images with captions, and a "results at a glance" table at the top |
| `docs/notes/` | The dated working notebook, one file per entry, named by date: measurements, experiments, dead ends and how each number was produced. `docs/engineering-notes.md` points to it |
| `docs/lessons-learned.md` | Each problem or decision in a fixed format (below), with a contents list grouped by phase and a "what I'd do next" list |
| `docs/decisions.md` | Every decision in section 6, with what was measured afterwards and whether it held |
| `docs/fault-report.md` | The Jepsen-style report: faults injected, histories checked, bugs found (each with its seed), and what it does not prove |
| `docs/img/` | Images rendered from real, redacted terminal or browser output (the GeoPulse docs-capture tool), each with a caption saying how and when it was made |

**Lessons-learned format** (as in GeoPulse):
- **Status:** Encountered, Caught before it happened, Anticipated (not yet encountered),
  or Decision.
- **Problem:** what happened, with the exact error when a copy of the output was saved.
- **Why it happened, how it was found, fix, prevention.**
- **Who did what:** which choices were mine, and what AI tools did.
- **Takeaway:** one or two sentences.
- For bugs found by simulation: the seed that reproduces it.

**Honesty rules:** each number says how it was measured and what it does not prove;
likely explanations that weren't reproduced are labelled as such; nothing local is
described as running on AWS.

### Showcase visuals

Each phase records the visuals that show its result at a glance. They are captured
while the system is running (a cluster can't be recaptured after teardown), from real
output only.

| Phase | Visuals to capture |
|---|---|
| 0 | Baseline latency histogram (p50/p99/p99.9 vs `k`); load-generator schedule vs achieved rate |
| 1 | Failover timeline: leader killed, writes paused, writable again (chart plus terminal output); snapshot catch-up |
| 2 | Latency vs fan-out width chart; a stale-map client being redirected (terminal) |
| 3 | Contention run summary (0 double assignments); Porcupine's history visualisation; TLC finding the planted protocol flaw |
| 4 | Simulation run summary (seeds run, bugs found); a failing seed replayed step by step |
| 5 | **GIF:** a Grafana dashboard during a live shard split under load (request rate steady, 0 errors, shard count changing) |
| 6 | p99/p99.9 at 1×, 2× and 5× load; before/after pprof flame graphs for the documented optimisation; gray-failure test with and without hedging |
| 7 | **GIF:** a rolling upgrade under load, nodes changing version one at a time with 0 failed requests |
| 8 | Nodes across three AZs (`kubectl get nodes` with zones); **GIF:** an AZ taken out while the service keeps running |
| 9 | Freshness chart from GeoPulse ping to index visibility |

**The README's main visual** is the strongest GIF available at the time: the live
shard split (Phase 5), later the AZ loss (Phase 8). Until then, the Phase 1 failover
timeline.

**Capture rules** (as in GeoPulse):
- Reuse the GeoPulse docs-capture tool: terminal output rendered as images, headless
  browser captures for dashboards, and GIFs from timed frames.
- Redact before rendering: account IDs, IPs, hostnames, user and computer names,
  resource and request IDs. A leak check runs on every image's text before it's saved.
- Every image has a caption saying what it shows, how it was made and when; shortened
  output says so; sped-up GIFs say so, with the frame interval.
- Dashboard captures use a time range that has already ended.
- Charts are generated by scripts in `bench/` from saved result files, so anyone can
  regenerate them.
- Keep GIFs under about 3 MB and 1,000 px wide, and PNGs under about 500 KB.

**Authorship:** the core distributed-systems code (the assignment state machine,
shard-map epochs, split handoff and the simulation harness) is written by an AI tool
under automated review; I review it, and may rewrite core parts by hand later. AI tools
help with scaffolding, infrastructure and reviews, and the docs say so.

---

## 13. Stretch goals (only after Phase 9)

- Multi-region: one region per city with cross-region failover.
- Index read replicas that follow the leader, to scale query capacity.
- Geofences: alert when a vehicle enters a zone, as a streaming join with the index.
- An own Raft implementation behind the same interface, tested with the same
  simulation harness.

---

## 14. Risks and scope control

| Risk | Control |
|---|---|
| Raft integration takes far longer than planned | Phase 1 is one shard only; no sharding until a single group passes its failure test |
| Simulation harness grows without end | Start with the assignment path and split handoff only |
| TLA+ becomes a project of its own | Model only the assign protocol and its invariants |
| AWS cost | Create-and-destroy sessions; Spot for the load generator |
| Results stay far below target | Measure in Phase 0, set honest targets, profile with pprof before scaling out |

---

## 15. Project summary

*GeoDispatch: a sharded, Raft-replicated real-time dispatch service (Go, gRPC, EKS
across three AZs). p99 of N ms at N queries/s, measured open-loop; zero double
assignments across N fault-injection runs checked for linearizability; a TLA+ model of
the assign protocol; live hot-shard splits and rolling upgrades with zero failed
requests; N bugs found by deterministic simulation, each replayable from a seed.*

GeoPulse ingests and analyses where vehicles are. GeoDispatch makes decisions on that
live data within milliseconds. It splits into a fast, rebuildable spatial index and a
Raft-backed source of truth, so each scales on its own axis, and its correctness claims
are proven with a specification, fault injection and linearizability checking rather
than by counting rows.
