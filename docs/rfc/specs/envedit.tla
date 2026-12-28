---------------------------- MODULE envedit ----------------------------
EXTENDS Naturals

(* The CLI edits a CPU request. A second writer may change the pool,
   lower the limit, or replace the Environment once. The first read
   identifies the target. A PUT with an old resourceVersion conflicts.
   One retry suffices for a single competing write. *)
CONSTANTS CheckUID, FreshFields, KeepLimits, Revalidate
VARIABLES phase, event, request, pool, limit
vars == <<phase, event, request, pool, limit>>

Init ==
    /\ phase = "read" /\ event = "none"
    /\ request = 1 /\ pool = 3 /\ limit = 4

Compete ==
    /\ phase = "read"
    /\ event' \in {"resize", "lower", "replace"}
    /\ pool' = IF event' = "resize" THEN 7 ELSE pool
    /\ limit' = IF event' = "lower" THEN 1 ELSE limit
    /\ phase' = "conflict"
    /\ UNCHANGED request

Refetch ==
    /\ phase = "conflict"
    /\ phase' = "retry"
    /\ UNCHANGED <<event, request, pool, limit>>

Allowed == (~CheckUID \/ event # "replace") /\ (~Revalidate \/ limit >= 2)
Commit ==
    /\ phase \in {"read", "retry"}
    /\ phase' = IF Allowed THEN "saved" ELSE "stopped"
    /\ request' = IF Allowed THEN 2 ELSE request
    /\ pool' = IF Allowed /\ ~FreshFields THEN 3 ELSE pool
    /\ limit' = IF Allowed /\ ~KeepLimits THEN 2 ELSE limit
    /\ UNCHANGED event

Next == Compete \/ Refetch \/ Commit
SameTarget == event = "replace" => request = 1
KeepResize == event = "resize" => pool = 7
KeepBound == limit = (IF event = "lower" THEN 1 ELSE 4)
Fits == request <= limit
Applied == phase \in {"saved", "stopped"} /\ event \in {"none", "resize"} => request = 2
========================================================================
