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
by me. That is recorded in [lessons learned](../lessons-learned.md#who-did-what); whether it
stays, or is rewritten by hand, is my decision for later.


