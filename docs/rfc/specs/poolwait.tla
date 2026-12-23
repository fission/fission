--------------------------- MODULE poolwait ---------------------------
EXTENDS Naturals

(* Two specialization slots and two requests per pod. A completed pod
   has one slot left after its initial caller. A CPU-limited pod can have
   spare slots but cannot deliver a queued request. Only a successful
   specialization calls SetSvcValue. All transitions hold the pool mutex.
   A woken caller returns to the regular admission path. *)
CONSTANTS PendingOnly, Wake, KeepPending
VARIABLES pending, hot, full, queued
vars == <<pending, hot, full, queued>>
Init == pending = 0 /\ hot = 0 /\ full = 0 /\ queued = 0
Used == pending + hot + full

Reserve ==
    /\ Used < 2
    /\ pending' = pending + 1
    /\ UNCHANGED <<hot, full, queued>>

Park ==
    /\ Used = 2
    /\ queued < pending + (IF PendingOnly THEN 0 ELSE hot)
    /\ queued' = queued + 1
    /\ UNCHANGED <<pending, hot, full>>

(* An unclaimed slot can become CPU limited before the next arrival.
   A successful handoff fills the pod. No request is directly admissible
   on any already published pod in this abstraction. *)
Finish(success) ==
    /\ pending > 0
    /\ pending' = pending - 1
    /\ hot' = IF success /\ queued = 0 THEN hot + 1 ELSE hot
    /\ full' = IF success /\ queued > 0 THEN full + 1 ELSE full
    /\ queued' = IF Wake /\ pending = 1 THEN 0
                 ELSE IF success /\ queued > 0 THEN queued - 1 ELSE queued

(* Delete the last published pod after function deletion. queued counts
   callers still waiting on channels, even if eviction removes the only
   references to those channels. pending counts reachable reservations. *)
DropLast ==
    /\ hot + full = 1
    /\ hot' = 0 /\ full' = 0
    /\ pending' = IF KeepPending THEN pending ELSE 0
    /\ UNCHANGED queued

Next == DropLast \/ Reserve \/ Park \/ Finish(TRUE) \/ Finish(FALSE) \/ UNCHANGED vars
W1HasProvider == queued > 0 => pending > 0
W2WithinCap == Used <= 2
=========================================================================
