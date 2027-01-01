------------------------------- MODULE Assign -------------------------------
(***************************************************************************)
(* The assign protocol, as the outline's assign flow describes it.        *)
(*                                                                        *)
(* Riders assign a vehicle at the version they last saw, with an          *)
(* idempotency key, and complete it with its fencing token. One ride      *)
(* request has one key: it may try one candidate after another with it.   *)
(* Each vehicle's assign goes to the vehicle's Raft group, taken here as  *)
(* one linearizable state machine that applies one request at a time.     *)
(* Between riders and groups is a network that loses, duplicates,        *)
(* reorders and delays requests and replies, with no bound: a request in  *)
(* it may be delivered any number of times, at any later moment, or       *)
(* never. That is what client retries and leader failover look like from  *)
(* the protocol's side: a request sent to a leader that died may still be *)
(* committed by the next one, and a retry is the same request again.      *)
(*                                                                        *)
(* Each group remembers the result of each key that succeeded in it, and *)
(* (with Settle) each key it aborted. A group knows nothing of another    *)
(* group's keys.                                                          *)
(*                                                                        *)
(* Configurations:                                                        *)
(* - SplitGroups: the vehicles of GroupA share one group, and every other *)
(*   vehicle has a group of its own (else all are in one group).          *)
(* - CrossGroupWait: a rider tries a candidate in another group only      *)
(*   once its tries in other groups were refused. FALSE with SplitGroups  *)
(*   is a known-bad client: TLC finds one key assigning two vehicles.     *)
(* - StaleClients: riders may send a complete for a ride already ended   *)
(*   (StaleComplete), which only the fencing token refuses.               *)
(* - CheckVersion = FALSE is the outline's planted flaw: an assign that   *)
(*   does not check the expected version. TLC must find it breaking       *)
(*   NoOrphan.                                                            *)
(* - EagerGiveUp = TRUE is a known-bad client that ends a ride request    *)
(*   when its current candidate refuses, though an earlier try may still  *)
(*   commit. TLC finds it breaking NoOrphan.                              *)
(* - Settle: the gateway's settling step, a requirement for Phase 2. A    *)
(*   try with no answer yet is settled in its group by a definitive abort *)
(*   for the same key, which the group remembers: a late try then never  *)
(*   commits there. A settled try counts as refused, so the rider may go  *)
(*   on to another group (CrossGroupWait) or end the request.             *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS Riders, Vehicles, MaxKeys, CheckVersion, EagerGiveUp, SplitGroups, GroupA, CrossGroupWait,
          StaleClients, Settle, NoRider, NoVehicle

NoKey == <<NoRider, 0>>

\* The Raft group a vehicle's assign goes to.
Group(v) == IF ~SplitGroups THEN "one group" ELSE IF v \in GroupA THEN "group A" ELSE v

VARIABLES
    veh,        \* each vehicle's state, in its group's state machine
    remembered, \* each group's remembered keys: a set of [key, g, res]
    msgs,       \* requests ever sent: each may be delivered again, at any time
    replies,    \* replies ever sent: each may be received again, at any time
    rider,      \* each rider's state
    assignedBy  \* history, for OneVehiclePerKey: every <<key, vehicle, version>> an assign gave

vars == <<veh, remembered, msgs, replies, rider, assignedBy>>

Init ==
    /\ veh = [v \in Vehicles |-> [avail |-> TRUE, ver |-> 1, tok |-> 0, holder |-> NoRider, key |-> NoKey]]
    /\ remembered = {}
    /\ msgs = {}
    /\ replies = {}
    /\ rider = [r \in Riders |-> [pc |-> "idle", n |-> 0, v |-> NoVehicle, akey |-> NoKey, ckey |-> NoKey,
                                  tok |-> 0, known |-> [v \in Vehicles |-> 1], tried |-> {}, refused |-> {},
                                  lastV |-> NoVehicle, lastTok |-> 0]]
    /\ assignedBy = {}

-----------------------------------------------------------------------------
(* Riders *)

\* An assign request for v, as rider r would send it now.
AssignTry(r, v) == [v |-> v, exp |-> rider[r].known[v]]
AssignMsg(r, v, k) == [type |-> "assign", key |-> k, rider |-> r, v |-> v, exp |-> rider[r].known[v], tok |-> 0]

\* A rider starts a ride request: it asks for a vehicle at the version it last saw,
\* with a new key.
StartAssign(r, v) ==
    /\ rider[r].pc = "idle"
    /\ rider[r].n < MaxKeys
    /\ LET k == <<r, rider[r].n + 1>>
       IN /\ msgs' = msgs \cup {AssignMsg(r, v, k)}
          /\ rider' = [rider EXCEPT ![r].pc = "assigning", ![r].n = @ + 1, ![r].v = v, ![r].akey = k,
                                    ![r].tried = {AssignTry(r, v)}, ![r].refused = {}]
    /\ UNCHANGED <<veh, remembered, replies, assignedBy>>

\* A rider waiting on a ride request tries another candidate with the same key (its
\* call timed out, say, or was refused). If an earlier try did take effect in the same
\* group, the key brings that assignment back. (Trying the same vehicle again at a newer
\* version is not modelled: TLC did not finish with it. A rider can do that as a new
\* ride request, with a new key, once the first has ended.) With CrossGroupWait, a candidate in another group
\* is tried only once every try in other groups was refused: that group cannot know
\* the key.
TryNext(r, v) ==
    /\ rider[r].pc = "assigning"
    /\ \A t \in rider[r].tried : t.v # v
    /\ CrossGroupWait => \A t \in rider[r].tried : Group(t.v) # Group(v) => t \in rider[r].refused
    /\ msgs' = msgs \cup {AssignMsg(r, v, rider[r].akey)}
    /\ rider' = [rider EXCEPT ![r].v = v, ![r].tried = @ \cup {AssignTry(r, v)}]
    /\ UNCHANGED <<veh, remembered, replies, assignedBy>>

\* A rider ends a ride request with no vehicle once every try of it was refused: with
\* the version check, a refused try can never succeed later, as versions only rise.
\* EagerGiveUp ends it when the current candidate refuses, with other tries open.
GiveUp(r) ==
    /\ rider[r].pc = "assigning"
    /\ IF EagerGiveUp THEN \E t \in rider[r].refused : t.v = rider[r].v
                      ELSE rider[r].tried \subseteq rider[r].refused
    /\ rider' = [rider EXCEPT ![r].pc = "idle", ![r].v = NoVehicle]
    /\ UNCHANGED <<veh, remembered, msgs, replies, assignedBy>>

\* A rider holding a vehicle ends the ride, with a new key and its token. (The complete
\* takes a key from MaxKeys too, so a ride started with the last key is never ended:
\* with it, AssignTwoGroupsThreeKeys.cfg did not finish when tried.)
StartComplete(r) ==
    /\ rider[r].pc = "holding"
    /\ rider[r].n < MaxKeys
    /\ LET k == <<r, rider[r].n + 1>>
       IN /\ msgs' = msgs \cup {[type |-> "complete", key |-> k, rider |-> r, v |-> rider[r].v, exp |-> 0, tok |-> rider[r].tok]}
          /\ rider' = [rider EXCEPT ![r].pc = "completing", ![r].n = @ + 1, ![r].ckey = k]
    /\ UNCHANGED <<veh, remembered, replies, assignedBy>>

\* A confused or slow client: an idle rider sends a complete for the ride it last ended,
\* with that ride's vehicle and token, under a new key, and does not wait for the answer.
\* The vehicle may by now be another rider's: only the fencing token keeps that ride.
StaleComplete(r) ==
    /\ StaleClients
    /\ rider[r].pc = "idle"
    /\ rider[r].n < MaxKeys
    /\ rider[r].lastV # NoVehicle
    /\ msgs' = msgs \cup {[type |-> "complete", key |-> <<r, rider[r].n + 1>>, rider |-> r, v |-> rider[r].lastV, exp |-> 0,
                           tok |-> rider[r].lastTok]}
    /\ rider' = [rider EXCEPT ![r].n = @ + 1, ![r].lastV = NoVehicle]
    /\ UNCHANGED <<veh, remembered, replies, assignedBy>>

\* The settling step (Settle): a rider waiting on a ride request sends a definitive
\* abort, with the request's key, to the group of a try that has no refusal yet. It is
\* a request like any other: it may be lost, repeated or delayed.
SendAbort(r, v) ==
    /\ Settle
    /\ rider[r].pc = "assigning"
    /\ \E t \in rider[r].tried : t.v = v /\ t \notin rider[r].refused
    /\ msgs' = msgs \cup {[type |-> "abort", key |-> rider[r].akey, rider |-> r, v |-> v, exp |-> 0, tok |-> 0]}
    /\ UNCHANGED <<veh, remembered, replies, rider, assignedBy>>

\* A rider takes a reply to the call it is waiting on; replies to other keys are
\* ignored. A success, for whichever vehicle it names, is the ride's vehicle. A refusal
\* marks the try it answers (the vehicle and the version it named) as refused, and
\* tells the rider the vehicle's version.
Receive(r, p) ==
    /\ p \in replies
    /\ \/ /\ rider[r].pc = "assigning" /\ p.key = rider[r].akey
          /\ CASE p.res.code = "ok" ->
                     rider' = [rider EXCEPT ![r].pc = "holding", ![r].v = p.res.v, ![r].tok = p.res.tok,
                                            ![r].known[p.res.v] = p.res.ver]
                \* An abort acknowledged: no try of the key in that group can commit now.
                [] p.res.code = "aborted" ->
                     rider' = [rider EXCEPT ![r].refused = @ \cup {t \in rider[r].tried : Group(t.v) = Group(p.res.v)}]
                [] OTHER ->
                     rider' = [rider EXCEPT ![r].refused = @ \cup {[v |-> p.res.v, exp |-> p.exp]},
                                            ![r].known[p.res.v] = p.res.ver]
       \/ /\ rider[r].pc = "completing" /\ p.key = rider[r].ckey /\ p.res.code = "ok"
          /\ rider' = [rider EXCEPT ![r].pc = "idle", ![r].v = NoVehicle, ![r].tok = 0,
                                    ![r].known[rider[r].v] = p.res.ver, ![r].lastV = rider[r].v, ![r].lastTok = rider[r].tok]
    /\ UNCHANGED <<veh, remembered, msgs, replies, assignedBy>>

-----------------------------------------------------------------------------
(* The groups *)

\* A reply names the request's expected version, so that the rider can tell which of
\* its tries it answers.
Reply(m, res) == replies' = replies \cup {[key |-> m.key, exp |-> m.exp, res |-> res]}

Known(m) == {x \in remembered : x.key = m.key /\ x.g = Group(m.v)}

\* Any request sent, delivered once more, to its vehicle's group.
Deliver(m) ==
    /\ m \in msgs
    /\ IF Known(m) # {}
          THEN \* a key that succeeded or was aborted in this group: its first result again
               /\ Reply(m, (CHOOSE x \in Known(m) : TRUE).res)
               /\ UNCHANGED <<veh, remembered, assignedBy>>
          ELSE LET w == veh[m.v] IN
               IF m.type = "abort"
                  THEN \* the key has not succeeded here: it never will
                       LET res == [code |-> "aborted", v |-> m.v, ver |-> 0, tok |-> 0]
                       IN /\ remembered' = remembered \cup {[key |-> m.key, g |-> Group(m.v), res |-> res]}
                          /\ Reply(m, res)
                          /\ UNCHANGED <<veh, assignedBy>>
               ELSE IF m.type = "assign"
                  THEN IF w.avail /\ (CheckVersion => w.ver = m.exp)
                          THEN LET res == [code |-> "ok", v |-> m.v, ver |-> w.ver + 1, tok |-> w.tok + 1]
                               IN /\ veh' = [veh EXCEPT ![m.v] = [avail |-> FALSE, ver |-> w.ver + 1, tok |-> w.tok + 1,
                                                                   holder |-> m.rider, key |-> m.key]]
                                  /\ remembered' = remembered \cup {[key |-> m.key, g |-> Group(m.v), res |-> res]}
                                  /\ assignedBy' = assignedBy \cup {<<m.key, m.v, w.ver + 1>>}
                                  /\ Reply(m, res)
                          ELSE /\ Reply(m, [code |-> "conflict", v |-> m.v, ver |-> w.ver, tok |-> 0])
                               /\ UNCHANGED <<veh, remembered, assignedBy>>
                  ELSE IF ~w.avail /\ w.tok = m.tok
                          THEN LET res == [code |-> "ok", v |-> m.v, ver |-> w.ver + 1, tok |-> m.tok]
                               IN /\ veh' = [veh EXCEPT ![m.v] = [avail |-> TRUE, ver |-> w.ver + 1, tok |-> w.tok,
                                                                   holder |-> NoRider, key |-> NoKey]]
                                  /\ remembered' = remembered \cup {[key |-> m.key, g |-> Group(m.v), res |-> res]}
                                  /\ Reply(m, res)
                                  /\ UNCHANGED assignedBy
                          ELSE /\ Reply(m, [code |-> "refused", v |-> m.v, ver |-> w.ver, tok |-> m.tok])
                               /\ UNCHANGED <<veh, remembered, assignedBy>>
    /\ UNCHANGED <<msgs, rider>>

\* A group forgets a key it remembers. Neither guard can see the rider; they stand for
\* the real rule, a day's retention, on two assumptions: no client retries a key for a
\* day, and no request stays in the network (or uncommitted in a Raft log) for a day.
\* So the rider no longer waits on the key, no vehicle of the group is assigned under
\* it, and the key's requests to the group are gone when it is forgotten. (TLC showed
\* the last assumption is needed: without it, a late try of a ride request, arriving
\* after its key is forgotten, assigns a vehicle to a rider who has moved on.)
Forget(x) ==
    /\ x \in remembered
    /\ LET r == x.key[1] IN
          ~(rider[r].pc = "assigning" /\ rider[r].akey = x.key) /\ ~(rider[r].pc = "completing" /\ rider[r].ckey = x.key)
    /\ \A v \in Vehicles : Group(v) = x.g => (veh[v].avail \/ veh[v].key # x.key)
    /\ remembered' = remembered \ {x}
    /\ msgs' = {m \in msgs : m.key # x.key \/ Group(m.v) # x.g}
    /\ UNCHANGED <<veh, replies, rider, assignedBy>>

\* The normal end of a run: every rider has used its keys and is idle, and nothing is
\* in flight or remembered. TLC's deadlock check stays on, but it guards little: a
\* request in flight can always be delivered once more, so a state with one never
\* counts as deadlocked, and a refused request stays in flight for good.
Done ==
    /\ \A r \in Riders : rider[r].pc = "idle" /\ rider[r].n >= MaxKeys
    /\ msgs = {}
    /\ remembered = {}
    /\ UNCHANGED vars

Next ==
    \/ Done
    \/ \E r \in Riders, v \in Vehicles : StartAssign(r, v)
    \/ \E r \in Riders, v \in Vehicles : TryNext(r, v)
    \/ \E r \in Riders : GiveUp(r)
    \/ \E r \in Riders : StartComplete(r)
    \/ \E r \in Riders : StaleComplete(r)
    \/ \E r \in Riders, v \in Vehicles : SendAbort(r, v)
    \/ \E r \in Riders, p \in replies : Receive(r, p)
    \/ \E m \in msgs : Deliver(m)
    \/ \E x \in remembered : Forget(x)

Spec == Init /\ [][Next]_vars

\* Riders are interchangeable: no invariant names one. TLC checks one state of each
\* set of states that differ only by renaming riders.
Symmetry == Permutations(Riders)

-----------------------------------------------------------------------------
(* Invariants *)

\* Every assigned vehicle belongs to a rider that is still waiting on the request
\* that assigned it, or holds it: no vehicle is given to a rider who has moved on.
\* (Model riders abandon a request only once every try was refused; a real one may
\* abandon it sooner, and its vehicle then waits for its lease to run out, which is
\* not modelled.)
NoOrphan ==
    \A v \in Vehicles : ~veh[v].avail =>
        LET r == veh[v].holder IN
            \/ rider[r].pc = "assigning" /\ rider[r].akey = veh[v].key
            \/ rider[r].pc \in {"holding", "completing"} /\ rider[r].v = v /\ rider[r].tok = veh[v].tok

\* One ride request, one assignment: no key has ever assigned twice, whether two vehicles
\* or the same vehicle at two versions (the outline's "never creates a second
\* assignment" for a retried key).
OneVehiclePerKey ==
    \A a, b \in assignedBy : a[1] = b[1] => a = b

\* At most one rider believes it holds a vehicle. (A rider that has sent its complete
\* has given the vehicle up: once the complete is applied, another rider may hold it
\* before the first hears back.)
OneHolder ==
    \A v \in Vehicles : Cardinality({r \in Riders : rider[r].pc = "holding" /\ rider[r].v = v}) <= 1

\* An acknowledged assignment is not lost: while its rider holds it, the shard has
\* the vehicle assigned to that rider with that token.
NoLostAck ==
    \A r \in Riders : rider[r].pc = "holding" =>
        /\ ~veh[rider[r].v].avail
        /\ veh[rider[r].v].holder = r
        /\ veh[rider[r].v].tok = rider[r].tok

=============================================================================
