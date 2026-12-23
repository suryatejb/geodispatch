------------------------------- MODULE Assign -------------------------------
(***************************************************************************)
(* The assign protocol of one assignment shard, as the outline's assign   *)
(* flow describes it.                                                     *)
(*                                                                        *)
(* Riders assign a vehicle at the version they last saw, with an          *)
(* idempotency key, and complete it with its fencing token. The shard is  *)
(* one linearizable state machine (what the Raft group provides): it      *)
(* applies one request at a time. Between riders and shard is a network   *)
(* that loses, duplicates, reorders and delays requests and replies, with *)
(* no bound: a request in it may be delivered any number of times, at     *)
(* any later moment, or never. That is what client retries and leader     *)
(* failover look like from the protocol's side: a request sent to a       *)
(* leader that died may still be committed by the next one, and a retry   *)
(* is the same request again.                                             *)
(*                                                                        *)
(* The shard remembers the result of each key that succeeded, and may     *)
(* forget it once the rider no longer waits on it (keys are kept a day,   *)
(* longer than any rider retries; a duplicate may still arrive later).    *)
(*                                                                        *)
(* CheckVersion = FALSE is the planted flaw: an assign that does not      *)
(* check the expected version. TLC must find it breaking NoOrphan.        *)
(***************************************************************************)
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS Riders, Vehicles, MaxKeys, CheckVersion, NoRider, NoVehicle

NoKey == <<NoRider, 0>>

VARIABLES
    veh,        \* the shard's vehicles
    remembered, \* the shard's remembered keys: a set of [key, res]
    msgs,       \* requests ever sent: each may be delivered again, at any time
    replies,    \* replies ever sent: each may be received again, at any time
    rider       \* each rider's state

vars == <<veh, remembered, msgs, replies, rider>>

Init ==
    /\ veh = [v \in Vehicles |-> [avail |-> TRUE, ver |-> 1, tok |-> 0, holder |-> NoRider, key |-> NoKey]]
    /\ remembered = {}
    /\ msgs = {}
    /\ replies = {}
    /\ rider = [r \in Riders |-> [pc |-> "idle", n |-> 0, v |-> NoVehicle, akey |-> NoKey, ckey |-> NoKey,
                                  tok |-> 0, known |-> [v \in Vehicles |-> 1]]]

-----------------------------------------------------------------------------
(* Riders *)

\* A rider asks for a vehicle at the version it last saw, with a new key.
StartAssign(r, v) ==
    /\ rider[r].pc = "idle"
    /\ rider[r].n < MaxKeys
    /\ LET k == <<r, rider[r].n + 1>>
       IN /\ msgs' = msgs \cup {[type |-> "assign", key |-> k, rider |-> r, v |-> v, exp |-> rider[r].known[v], tok |-> 0]}
          /\ rider' = [rider EXCEPT ![r].pc = "assigning", ![r].n = @ + 1, ![r].v = v, ![r].akey = k]
    /\ UNCHANGED <<veh, remembered, replies>>

\* A rider holding a vehicle ends the ride, with a new key and its token.
StartComplete(r) ==
    /\ rider[r].pc = "holding"
    /\ rider[r].n < MaxKeys
    /\ LET k == <<r, rider[r].n + 1>>
       IN /\ msgs' = msgs \cup {[type |-> "complete", key |-> k, rider |-> r, v |-> rider[r].v, exp |-> 0, tok |-> rider[r].tok]}
          /\ rider' = [rider EXCEPT ![r].pc = "completing", ![r].n = @ + 1, ![r].ckey = k]
    /\ UNCHANGED <<veh, remembered, replies>>

\* A rider takes a reply to the call it is waiting on; replies to other keys are
\* ignored.
Receive(r, p) ==
    /\ p \in replies
    /\ \/ /\ rider[r].pc = "assigning" /\ p.key = rider[r].akey
          /\ IF p.res.code = "ok"
                THEN rider' = [rider EXCEPT ![r].pc = "holding", ![r].tok = p.res.tok,
                                            ![r].known[rider[r].v] = p.res.ver]
                ELSE rider' = [rider EXCEPT ![r].pc = "idle", ![r].v = NoVehicle,
                                            ![r].known[rider[r].v] = p.res.ver]
       \/ /\ rider[r].pc = "completing" /\ p.key = rider[r].ckey
          /\ rider' = [rider EXCEPT ![r].pc = "idle", ![r].v = NoVehicle, ![r].tok = 0,
                                    ![r].known[rider[r].v] = p.res.ver]
    /\ UNCHANGED <<veh, remembered, msgs, replies>>

-----------------------------------------------------------------------------
(* The shard *)

Reply(k, res) == replies' = replies \cup {[key |-> k, res |-> res]}

\* Any request sent, delivered once more.
Deliver(m) ==
    /\ m \in msgs
    /\ IF \E x \in remembered : x.key = m.key
          THEN \* a key that succeeded: its first result again
               /\ Reply(m.key, (CHOOSE x \in remembered : x.key = m.key).res)
               /\ UNCHANGED <<veh, remembered>>
          ELSE LET w == veh[m.v] IN
               IF m.type = "assign"
                  THEN IF w.avail /\ (CheckVersion => w.ver = m.exp)
                          THEN LET res == [code |-> "ok", ver |-> w.ver + 1, tok |-> w.tok + 1]
                               IN /\ veh' = [veh EXCEPT ![m.v] = [avail |-> FALSE, ver |-> w.ver + 1, tok |-> w.tok + 1,
                                                                   holder |-> m.rider, key |-> m.key]]
                                  /\ remembered' = remembered \cup {[key |-> m.key, res |-> res]}
                                  /\ Reply(m.key, res)
                          ELSE /\ Reply(m.key, [code |-> "conflict", ver |-> w.ver, tok |-> 0])
                               /\ UNCHANGED <<veh, remembered>>
                  ELSE IF ~w.avail /\ w.tok = m.tok
                          THEN LET res == [code |-> "ok", ver |-> w.ver + 1, tok |-> m.tok]
                               IN /\ veh' = [veh EXCEPT ![m.v] = [avail |-> TRUE, ver |-> w.ver + 1, tok |-> w.tok,
                                                                   holder |-> NoRider, key |-> NoKey]]
                                  /\ remembered' = remembered \cup {[key |-> m.key, res |-> res]}
                                  /\ Reply(m.key, res)
                          ELSE /\ Reply(m.key, [code |-> "refused", ver |-> w.ver, tok |-> m.tok])
                               /\ UNCHANGED <<veh, remembered>>
    /\ UNCHANGED <<msgs, rider>>

\* The shard forgets a key whose rider no longer waits on it.
Forget(x) ==
    /\ x \in remembered
    /\ LET r == x.key[1] IN
          ~(rider[r].pc = "assigning" /\ rider[r].akey = x.key) /\ ~(rider[r].pc = "completing" /\ rider[r].ckey = x.key)
    /\ remembered' = remembered \ {x}
    /\ UNCHANGED <<veh, msgs, replies, rider>>

Next ==
    \/ \E r \in Riders, v \in Vehicles : StartAssign(r, v)
    \/ \E r \in Riders : StartComplete(r)
    \/ \E r \in Riders, p \in replies : Receive(r, p)
    \/ \E m \in msgs : Deliver(m)
    \/ \E x \in remembered : Forget(x)

Spec == Init /\ [][Next]_vars

\* Riders are interchangeable: no invariant names one. TLC checks one state of each
\* set of states that differ only by renaming riders.
Symmetry == Permutations(Riders)

-----------------------------------------------------------------------------
(* Invariants *)

\* Every assigned vehicle belongs to a rider that is waiting for that very assign,
\* or holds it: no vehicle is given to a rider who has moved on.
NoOrphan ==
    \A v \in Vehicles : ~veh[v].avail =>
        LET r == veh[v].holder IN
            /\ rider[r].v = v
            /\ \/ rider[r].pc = "assigning" /\ rider[r].akey = veh[v].key
               \/ rider[r].pc \in {"holding", "completing"} /\ rider[r].tok = veh[v].tok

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
