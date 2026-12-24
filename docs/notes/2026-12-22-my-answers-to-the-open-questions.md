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
[`bench/results/phase0/summary.md`](../../bench/results/phase0/summary.md): one `indexd`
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
[lessons learned](../lessons-learned.md#who-did-what).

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

