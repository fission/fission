---------------------------- MODULE cronowner ----------------------------
(* One live schedule, one update already read by a reconciler, and a
   queued delivery for the old schedule. Removal or shutdown may race
   publication. Cancellation revokes queued work for that registration. *)
CONSTANTS Prune, CheckLive, CancelOld, StopAll
VARIABLES member, running, schedule, pending, delivery, stale
vars == <<member,running,schedule,pending,delivery,stale>>
Init ==
    /\ member = TRUE /\ running = TRUE /\ schedule = "old"
    /\ pending = TRUE /\ delivery = TRUE /\ stale = FALSE
Update ==
    /\ pending /\ running /\ pending' = FALSE
    /\ schedule' = IF member \/ ~CheckLive THEN "new" ELSE schedule
    /\ delivery' = (delivery /\ (~CancelOld \/ schedule' = "old"))
    /\ UNCHANGED <<member,running,stale>>
Offboard ==
    /\ member /\ running /\ member' = FALSE
    /\ schedule' = IF Prune THEN "none" ELSE schedule
    /\ delivery' = (delivery /\ ~(CancelOld /\ Prune))
    /\ UNCHANGED <<running,pending,stale>>
Stop ==
    /\ running /\ running' = FALSE /\ pending' = FALSE
    /\ schedule' = IF StopAll THEN "none" ELSE schedule
    /\ delivery' = (delivery /\ ~(CancelOld /\ StopAll))
    /\ UNCHANGED <<member,stale>>
Dispatch ==
    /\ delivery /\ delivery' = FALSE /\ stale' = (schedule # "old")
    /\ UNCHANGED <<member,running,schedule,pending>>
Next == Update \/ Offboard \/ Stop \/ Dispatch \/ (~running /\ ~delivery /\ UNCHANGED vars)
LiveOnly == (~member \/ ~running) => schedule = "none"
NoOldDelivery == ~stale
Preserve == (running /\ member) => schedule # "none"
============================================================================
