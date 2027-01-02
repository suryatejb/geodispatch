# Decisions

Every decision in section 6 of the [outline](outline.md), with what was measured after it
was taken and whether it held. A decision that no phase has tested yet says so, and names
the phase that will. Numbers link to where they were produced.

| # | Decision | Tested in | Status |
|---|---|---|---|
| D1 | Two tiers: soft spatial index plus Raft assignment tier | Phases 0 to 3 | Index tier built; one Raft group of the assignment tier built, not yet measured |
| D2 | etcd's Raft library | Phase 1 | Built on; checked under faults, not yet measured |
| D3 | Shard the index by H3 parent cell | Phases 0 and 2 | H3 index held in Phase 0; sharding not yet |
| D4 | Conditional writes, idempotency keys and fencing tokens | Phases 1 and 3 | Built; checked on one group; contention at scale not yet |
| D5 | Cached shard maps with epochs and redirects | Phase 2 | Not yet tested |
| D6 | Hedged requests only for reads | Phase 6 | Not yet tested |
| D7 | Three AZs | Phase 8 | Not yet tested |
| D8 | Go | Every phase | Partly tested: its tools held in Phase 0; GC pauses not yet measured |
| D9 | Open-loop load generation with HdrHistogram | Phase 0 | Held |
| A1 | Assumption: `h3-go` uses cgo | Phase 0 | Did not hold: v4.6.0 is pure Go |

## D1: two tiers

**Phase 0:** only the index tier exists, as one process (`indexd`): an in-memory H3 index,
last-writer-wins by each vehicle's `seq`. Its updates are idempotent: a duplicate or older
update is counted and ignored, not applied
([lesson](lessons-learned.md#a-duplicate-and-a-late-update-are-not-errors)). The
assignment tier begins in Phase 1, and the two meet in Phase 3.

**Phase 1, so far:** one Raft group of the assignment tier, three `assignd` replicas, is
built and on `main`, with no Phase 1 measurement yet (2026-12-31).

## D2: etcd's Raft library

**Phase 1, so far:** the replicas use `go.etcd.io/raft/v3` v3.7.0, on a write-ahead log
of their own, with `CheckQuorum` and `PreVote` on. The library has held under the
[fault report](fault-report.md)'s checks: lost, delayed and cut-off messages, kills,
power cuts and a follower that catches up from a snapshot. Two things it left to the
replica's loop were bugs or gaps there: a write waiting on a follower that installs a
snapshot was never answered, fixed in #28
([notes](notes/2026-12-23-a-write-waiting-on-a-replica-that-installs-a-snapshot.md)),
and the replica's loop neither ticks nor answers messages while it installs a snapshot:
on CI, followers installing a snapshot showed gaps of 980 ms, 1.28 s and 2.36 s
([block 13's notes](notes/2026-12-24-block-13-the-stalls-on-ci-and-the-election-timeouts-limit.md);
#52, open). Measured on one machine
([results](results.md#phase-1-one-replicated-assignment-shard-in-progress)): a leader
killed under load left the group writable again within 1.88 s in all 10 runs, almost all
of it the election timeout the library draws. A commit first took about 0.75 s at the
median even at 250 assigns a second, because each replica synced its log once for every
message it took ([#90](https://github.com/suryatejb/geodispatch/issues/90)). After the fix
([#94](https://github.com/suryatejb/geodispatch/pull/94)), the median commit took 6.7 ms
at 250 a second, and every run's assign p99 was under 500 ms there; at 500 a second one
run's was 871 ms, likely from snapshots taken on the replica's loop (not tested). So the
library holds at the median; whether its snapshots on the loop can be kept off the tail
is open.

## D3: shard the index by H3 parent cell

**Phase 0** tested the index itself, before any sharding:

- **Correctness:** nearest-k answers match a brute-force search over every vehicle, at
  resolutions 8, 9 and 10, in cities, around a pentagon, at the date line and at the
  pole. A planted bug that stopped searching once k vehicles were found was caught by the
  same test
  ([lesson](lessons-learned.md#finding-k-vehicles-is-not-a-reason-to-stop-searching)).
- **Resolution:** at k = 10, 2,000 queries/s and 10,000 updates/s, the server's query p99
  was 0.20 ms at resolution 8, 0.13 ms at 9 and 0.11 ms at 10, and the generator's p99
  1.49, 1.47 and 1.48 ms ([results](results.md#phase-0-skeleton-and-baseline)). 9 stays
  the default.
- **Not yet tested:** sharding by parent cell, and hot spots (Phase 2, then Phase 5).

## D4: conditional writes, idempotency keys and fencing tokens

**Phase 1, so far:** the state machine that holds them is built (`internal/assign`). A
contended history on one group, with each replica killed in turn, is checked for
linearizability with Porcupine, and the protocol is modelled in TLA+ and checked with
TLC ([fault report](fault-report.md)). TLC showed that idempotency keys, kept per group,
are not enough on their own across groups: the gateway must not try a second group with
the same key while a try in another is open, a rule for Phase 2
([notes](notes/2026-12-23-the-tla-model-of-the-assign-protocol.md)). Phase 3 tests them
under contention at scale.

## D5: cached shard maps with epochs and redirects

Not yet tested (Phase 2).

## D6: hedged requests only for reads

Not yet tested (Phase 6).

## D7: three AZs

Not yet tested (Phase 8).

## D8: Go

**Phase 0:** the tools that come with Go each caught a planted fault: the race detector
an unsynchronised map access, the fuzzer a missing range check on latitude, and the mutex
profile the waits behind a reader that held the index lock (see the
[engineering notes](engineering-notes.md)). One process kept up with 1,280,000 updates/s. At 10,000
updates/s, it gave a nearest-k p99.9 of 1.82 ms at 2,000 queries/s. The garbage collector's pauses were
not measured on their own yet.

## D9: open-loop load generation with HdrHistogram

**Phase 0:** `cmd/loadgen` sends on a fixed schedule and measures each request from the
time it was due, so a stalled server shows up in the numbers instead of slowing the
generator down. Shown with a planted pause of 200 ms every 5 s: the p99 from the
scheduled time rose from 1.7 ms to 155 ms, close to the 150 ms the schedule predicts,
while the p99 from the send time stayed at 3.5 ms
([notes](notes/2026-12-20-phase-0-the-load-generator.md#proof-that-it-sees-a-stalled-server)). A run that sends
less than 99% of its schedule is marked invalid, and its latencies are left out of every
median; its share sent still counts, for example in the lock rule's first condition. In the baseline, all 64 runs were judged by this rule. 62
met it; the two that did not were at the step where the server had stopped keeping up.

## A1: the assumption that `h3-go` uses cgo

Did not hold. From v4.6.0, `h3-go` is written in pure Go, and every service builds with
`CGO_ENABLED=0`; CI checks that nothing needs cgo
([lesson](lessons-learned.md#the-spatial-library-no-longer-needs-a-c-compiler)). On
2026-12-22 I had the outline's line on cgo corrected to say so; nothing else in the
outline changed.
