## 2026-12-23: the TLA+ model of the assign protocol

An AI tool wrote this, and I have not reviewed it.

The outline's specification check (section 7): "TLA+ model of the assign protocol,
checked with TLC", with "a version of the protocol without the version check" as the
known-bad input. The model is `spec/Assign.tla`; `tools/tlc.sh` runs TLC on it (it takes
a configuration's file name, found in `spec/`), and the CI job `spec` runs every
configuration below, and checks that `tools/tlc.sh` refuses a jar that is not the
pinned one.

### What the model says

Riders assign a vehicle at the version they last saw, with an idempotency key, and
complete it with its fencing token. One ride request has one key: the rider may try
another candidate with it while it waits (its call timed out, or was refused). Each
assign goes to the vehicle's Raft group, taken to be one linearizable state machine:
it applies one request at a time. Between riders and groups is a network that loses,
duplicates, reorders and delays requests and replies with no bound: a request may be
delivered any number of times, at any later moment, or never. That is what client
retries and leader failover look like from the protocol's side: a request sent to a
leader that died may still be committed by the next one, and a retry is the same
request again.

Each group remembers the result of each key that succeeded in it, and knows nothing of
another group's keys. That is what `internal/assign` does: its state machine, one per
shard, keeps a key only when the command succeeded (`Apply` in
`internal/assign/machine.go`: "Only a success is remembered"). A rider ends a ride request with no vehicle once every try of it
was refused: with the version check, a refused try can never succeed later, as versions
only rise. A reply names the version its request expected, so a rider can tell which
try it answers.

A group may forget a key once its rider no longer waits on it and no vehicle of the
group is assigned under it; forgetting also drops the key's requests to that group
still in the network. That stands for the real rule, a day's retention, on two
assumptions: no client retries a key for a day, and no request stays in the network, or
uncommitted in a Raft log, for a day. TLC showed the second assumption is needed (below).

Some riders are confused or slow clients (`StaleClients`): once a ride has ended, the
rider may send a complete for it again, with its old vehicle and token, under a new key,
and not wait for the answer. By then the vehicle may be another rider's, and only the
fencing token keeps that ride.

A run ends when every rider has used its keys, is idle, and nothing is in flight or
remembered (`Done`). TLC's deadlock check stays on, but it guards little: a request in
flight can always be delivered once more, so a state with one never counts as
deadlocked, and a refused request stays in flight for good.

Invariants:

- **NoOrphan:** every assigned vehicle belongs to a rider that is waiting on that very
  key, or holds it, or is completing it. No vehicle is given to a rider who has moved on.
- **OneHolder:** at most one rider believes it holds a given vehicle.
- **NoLostAck:** while a rider holds an acknowledged assignment, its group has that
  vehicle assigned to that rider with that token.
- **OneVehiclePerKey:** no key has ever assigned twice: a history variable records the
  key, the vehicle and the new version of every assign that succeeded, and no two
  records may share a key. So one key assigning two vehicles breaks it, and so does one
  key assigning the same vehicle twice, at two versions. This is the outline's "never
  creates a second assignment" over the whole run, not only the current state.

### The settling step

The two gateway rules TLC found (below) are Phase 2 requirements: I decided on
2026-12-23 that when a try's outcome is unknown, the gateway settles it in that try's
group with a definitive step for the same idempotency key, for example a committed
abort, before it tries another group. The model has that step behind the constant
`Settle`. A rider waiting on a ride request may send an abort, with the request's key,
to the group of any try that has no refusal yet. The abort is a request like any other:
it can be lost, repeated or delayed. A group that has not seen the key succeed records
the key as aborted and answers "aborted"; from then on every try of that key in the
group gets "aborted" back, so a late try can never commit there. A group that has seen
the key succeed answers with that success, and the rider takes the vehicle. A rider that
hears "aborted" counts every try of the key in that group as refused, so it may try
another group, or end the request.

`internal/assign` has no abort yet, and remembers only successes: the step is what
Phase 2 must build, and the model checks that it is enough. The model also needs the
abort to be remembered, and the rider to wait for its answer: the planted faults below
remove each.

The model shows a second requirement. Forgetting a key also drops that key's requests
still in the network, and the model is safe only because of that: with the requests
kept, TLC finds a late try that commits after the key was forgotten, even with both
guards on forgetting in place (`forget-keeps-requests`, below). The real system can't
drop a request in flight, so it needs a bound instead: a request's lifetime, from the
gateway's send to the last moment a replica may apply it, must be shorter than the
time a key is kept. The replica must enforce it, for example with a deadline in the
command that the state machine checks against the entry's time. The model's dropping of
the messages stands for that bound. An aborted key is kept like a successful one, so
the bound covers it too.

These, the settling step and the bounded request lifetime, are Phase 2 requirements,
with a third the settling step brings: a key is not forgotten while its ride request is
open, since the abort's record is what refuses a later try (the planted faults, below).
None of them is written into `docs/outline.md` yet.

### Results

TLC from the TLA+ tools v1.7.4 jar, SHA-256
`936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88`, with Java 21,
`-Xmx2g` and 2 workers, symmetry over riders, 2 riders.

| Configuration | What it is | Result |
|---|---|---|
| `Assign.cfg` | as built, 1 vehicle, 3 keys per rider (a ride, its complete, a stale complete or a second ride) | no error: 14,400 distinct states, depth 30 |
| `AssignTwoVehicles.cfg` | as built, 2 vehicles in one group, 2 keys per rider | no error: 8,794 distinct states, depth 23 |
| `AssignThreeVehicles.cfg` | as built, 3 vehicles in one group, 2 keys per rider | no error: 100,291 distinct states, depth 25 |
| `AssignTwoGroups.cfg` | as built, 2 vehicles in two groups, 2 keys per rider | no error: 1,731 distinct states, depth 21 |
| `AssignMixedGroups.cfg` | as built, v1 and v2 in one group, v3 in another, 2 keys per rider | no error: 13,799 distinct states, depth 23 |
| `AssignTwoGroupsThreeKeys.cfg` | as built, 2 vehicles in two groups, 3 keys per rider, no stale clients | no error: 318,275 distinct states, depth 38 |
| `AssignTwoGroupsSettle.cfg` | the settling step, 2 vehicles in two groups, 1 key per rider | no error: 13,267 distinct states, depth 27 |
| `AssignMixedGroupsSettle.cfg` | the settling step, v1 and v2 in one group, v3 in another, 1 key per rider | no error: 502,843 distinct states, depth 30 |
| `AssignTwoGroupsSettleOneRider.cfg` | the settling step, 2 vehicles in two groups, 1 rider with 4 keys | no error: 2,249,481 distinct states, depth 53 |
| `AssignNoVersionCheck.cfg` | the planted flaw: no version check | NoOrphan violated |
| `AssignEagerGiveUp.cfg` | a client that gives up while a try is open | NoOrphan violated |
| `AssignTwoGroupsNoWait.cfg` | a client that tries another group while a try is open | OneVehiclePerKey violated |

The distinct counts of a run that finishes are the same in every run; for a run that
stops on a violation, the count and the trace TLC prints first can differ with 2
workers. The evidence is the fault run on the PR's final commit, in the latest
`2026-12-23/proofs-tla*` folder, with every run's output and how long each took.

The settling step with 2 riders and 2 keys each (a ride and its complete) did not
finish: after 10 minutes TLC had found 10,057,395 distinct states and no violation,
with 2,009,485 still queued (evidence `2026-12-23/tla-settle-larger`, which holds the
spec it ran: this pull request's, but for the wording of one comment). So the settling
step is checked in full with two riders contending for one ride request each, and over
whole rides with one rider; two riders over whole rides only that far.

The planted flaw: both riders ask for the vehicle at the same version; one gets it, the
other is refused and gives up. The first completes, and the vehicle is free again. Then
a duplicate of the refused request, still in the network, arrives; with no version
check it gives the vehicle to a rider who no longer asks for it. With the check, it
names a version the vehicle has left behind, and is refused again.

### What TLC found on the way

- **Keys are per group.** The outline sends each assign to the vehicle's Raft group, so
  a group cannot know that a key already succeeded in another. A rider whose try in one
  group timed out, and which then tries a candidate in another group with the same key,
  can get both vehicles assigned to one ride (`AssignTwoGroupsNoWait.cfg`). The model's
  client therefore tries a candidate in another group only once its tries in other
  groups were refused (`CrossGroupWait`), and TLC finds no violation with that rule. A
  try with no answer is then settled by the step above. `AssignMixedGroups.cfg` checks the rule with two
  vehicles in one group beside a third in another. (A reviewer found this; the first models had one
  key memory for every vehicle, which hid it.)
- **Giving up.** A rider that ends a ride request when its current candidate refuses,
  while an earlier try is still open, is unsafe (`AssignEagerGiveUp.cfg`): the earlier
  try commits after the rider gave up, and the vehicle is held until its lease runs out.
  The model's client gives up only when every try was refused.
- **The retention assumption.** Before forgetting dropped the key's requests still in
  the network, TLC found a late try of a ride request, arriving after its key was
  forgotten, assigning a vehicle to a rider who had moved on.
- **The first OneHolder was wrong.** The AI tool's first OneHolder counted a rider that
  had sent its complete as still holding; once the complete is applied another rider
  may get the vehicle before the first hears back. OneHolder counts holding riders only.
- **State space.** With 4 keys per rider and no symmetry, TLC did not finish, and the
  AI tool stopped it. Letting a rider try the same vehicle again at a newer version,
  within one ride request, did not finish either; that retry is not modelled (a rider
  can make it as a new ride request). Neither run's output was saved.

### Planted faults

Each invariant has a fault that trips it, with that invariant alone in the
configuration: the group remembering no key (NoOrphan), an assign that skips the status
check (NoLostAck), a rider that stays holding after its complete (OneHolder), and the
cross-group rule removed (OneVehiclePerKey). With no key memory and no version check, a
duplicate of a ride's assign commits again after its complete, the same vehicle under
the same key at a later version: OneVehiclePerKey catches that only because its records
hold the version (the same fault, with records of key and vehicle only, ran to TLC's 10-minute
limit without a violation and without finishing).
The other faults in the protocol and the client run against the six as-built
configurations, one after another, until TLC first reports a violation: the token not raised (in both the reply and the vehicle), forgetting
that keeps the key's requests, both guards on forgetting removed, a fresh key for each
candidate, giving up with a try open, a success taken as the requested vehicle, and the
token check removed from complete (caught through the stale clients: a stale complete
ends another rider's ride). The token check removed also runs against
`AssignTwoGroupsSettleOneRider.cfg` alone (`no-token-check-settle`), where the one rider's
stale complete ends its own next ride. Against the three settling configurations: the abort not
remembered, the abort taken as a refusal without waiting for its answer, an abort that
overrides an earlier success, and an "aborted" answer that marks every try of the key
refused, not only those in that group. Two of these also run with OneVehiclePerKey alone in
`AssignTwoGroupsSettle.cfg`: the abort not remembered, and not awaited. Each then
leads to the double assignment the settling step exists to prevent: a try in one group
with no answer, a vehicle taken in the other, and the first try committing late under
the same key. The two forgetting faults also run against the settling
configurations, where an aborted key can be forgotten too, and so does the guard that
keeps a key while its rider waits, removed alone, against `AssignMixedGroupsSettle.cfg`
with the deadlock check off, as it was found (see below). A deadlock is never counted as a catch.

Expected not caught, and not counted. Each was run against all nine configurations,
with the deadlock check off, so that no run stops at a deadlock before it reaches a
violation (evidence `2026-12-23/tla-expected-nodeadlock`, run on 129587b, whose spec
this pull request's final commit keeps):

- The guard that keeps a key while it is assigned, removed alone: no error in any of
  the nine. Forgetting also drops the key's requests still in the network, so nothing
  can come back to use what was forgotten.
- Forgetting removed altogether: no error in any of the nine. It breaks no safety
  property, and the deadlock check cannot see it.

The guard that keeps a key while its rider waits, removed alone, was in this list too:
it was taken to be unneeded for safety, since a rider waiting on a forgotten key still
gets its reply. It finds no error in the six as-built configurations or in
`AssignTwoGroupsSettle.cfg`, and `AssignTwoGroupsSettleOneRider.cfg` ran to the
10-minute limit without finishing. But in `AssignMixedGroupsSettle.cfg` TLC found
NoOrphan violated: a rider tries a vehicle, sends an abort for that try, and the group
applies the abort and remembers it; the key is then forgotten while the rider waits,
which also drops the try's request still in flight. The rider tries a second vehicle in
the same group. The "aborted" answer then marks both tries refused, and the rider gives
up; the second try's assign arrives, finds no record of the abort, and commits, with
nobody waiting for it. So once the gateway settles, a key must not be forgotten while
its ride request is open: the abort's record is what refuses a later try. That fault is
now counted (above). The guards stand for the real rule, a day's retention, and are
kept because the real system cannot drop requests in flight.

### What the model does not cover

- Raft itself: each group is taken to be linearizable. The Porcupine check (#22, on
  main) tests that claim on real histories.
- Leases and their expiry, renew, the lease check on complete, offline vehicles, and
  the `Current` read the failure test uses. The fencing token is exercised only by
  stale clients. With the token's check removed from complete, TLC finds a lost
  acknowledgement (NoLostAck) in `Assign.cfg` and in
  `AssignTwoGroupsSettleOneRider.cfg`; the other seven configurations pass without it.
  In `AssignTwoGroupsSettleOneRider.cfg` the one rider's stale complete ends that same
  rider's next ride on the vehicle, so a rider can harm its own later ride, not only
  another rider's. `StaleClients` adds states there (2,249,481 distinct states, against
  2,213,281 with it off) and none in the other two settling configurations (13,267 and
  502,843 either way). The AI tool ran this check on the model (evidence
  `tla-token-1e4459e`), and the fault `no-token-check-settle` now counts the second
  catch. Outline invariant 6 is checked for a client that sends a
  complete after its ride ended, not for a holder whose lease ran out. Modelling expiry
  is a follow-up; it also changes what OneHolder can promise, since a former holder
  only learns of the expiry later.
- Liveness. Only safety is checked. A request can always be delivered once more, so a
  run with requests in flight never deadlocks, and the deadlock check guards only the
  states with nothing in flight.
- A complete without a key: every complete here carries one. Riders abandon a request
  only when every try was refused. Keys are never reused. A rider does not retry the
  same vehicle within one ride request. Messages are never lost for good: a lost
  message is one never delivered, and a refused one stays in flight.
- The complete of a ride started with a rider's last key: the complete takes a key too,
  so that ride is never ended. Letting it end made `AssignTwoGroupsThreeKeys.cfg` grow
  without finishing; that run was not saved.
- Only 2 riders. Two vehicles in one group with 3 keys per rider did not finish (that
  run, of an earlier version of the model, had no stale clients): after
  4 minutes TLC had found 3,368,492 distinct states and no violation, with 641,006
  states still queued (its configuration and output are in the evidence folder
  `2026-12-23/tla-larger`, run on 652c657). So a second ride in one group with two
  vehicles is checked only that far; with two groups it is checked in full, without
  stale clients, and three vehicles with one ride each. A bug that needs three riders is outside what was checked.
- The jar's hash was taken from the download itself: GitHub publishes no digest for
  this release's files. Its size matches the release listing.
