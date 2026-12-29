---------------------------- MODULE specwrite ----------------------------
(* A list, a spec update, and an optional pending status write for a Package.
   The API compares resource versions on both writes. A retry reads the
   current resource and checks it against the original decision. *)
CONSTANTS Identity, Ownership, KeepMetadata, CheckBuild, CheckGeneration
VARIABLES phase, live, snapshot, proposal, event, applied, queued

Original == [uid |-> 1, owner |-> "a", gen |-> 1, rv |-> 1,
             finalizer |-> TRUE, building |-> FALSE]
Init ==
    /\ phase = "spec" /\ live = Original /\ snapshot = Original
    /\ proposal = Original /\ event = "none"
    /\ applied = FALSE /\ queued = FALSE

Race ==
    /\ phase \in {"spec", "status"} /\ event = "none"
    /\ event' \in {"replace","transfer","edit","start","status"}
    /\ live' = [live EXCEPT !.rv = 2,
                 !.uid = IF event' = "replace" THEN 2 ELSE @,
                 !.owner = IF event' = "transfer" THEN "b" ELSE @,
                 !.gen = IF event' = "edit" THEN 3 ELSE @,
                 !.building = (event' = "start")]
    /\ UNCHANGED <<phase, snapshot, proposal, applied, queued>>

Conflict ==
    /\ phase \in {"spec","status"} /\ live.rv # proposal.rv
    /\ proposal' = live
    /\ phase' = IF (Identity /\ live.uid # snapshot.uid)
                   \/ (Ownership /\ live.owner # snapshot.owner)
                   \/ (CheckGeneration /\ live.gen # snapshot.gen)
                   \/ (CheckBuild /\ live.building)
                THEN "stop" ELSE phase
    /\ UNCHANGED <<live, snapshot, event, applied, queued>>

Apply ==
    /\ phase = "spec" /\ live.rv = proposal.rv
    /\ live' = [live EXCEPT !.gen = 2, !.rv = 3, !.finalizer = (KeepMetadata /\ @)]
    /\ applied' = TRUE /\ phase' = "status"
    /\ snapshot' = live' /\ proposal' = live'
    /\ UNCHANGED <<event, queued>>

Queue ==
    /\ phase = "status" /\ live.rv = proposal.rv
    /\ phase' = "done" /\ queued' = TRUE
    /\ UNCHANGED <<live, snapshot, proposal, event, applied>>

Next == Race \/ Conflict \/ Apply \/ Queue
SameUID == live.uid # 1 => ~queued /\ ~(applied /\ snapshot.uid # 1)
SameOwner == live.owner # "a" => ~queued /\ ~(applied /\ snapshot.owner # "a")
KeepFinalizer == live.finalizer
NoRewind == live.building => ~queued /\ ~snapshot.building
KeepEdit == event = "edit" => live.gen = 3 /\ ~queued
StatusRetry == event \in {"none","status"} => phase # "stop"
=========================================================================
