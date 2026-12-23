---------------------------- MODULE poolreap ----------------------------
(* One function generation and one address. ListOldForPool chooses an
   idle candidate. Between list and removal, the executor can admit a
   request, the router can refresh Atime, or another pod can reuse the
   address. "old" means the current Atime passes the idle threshold.
   The cache lock makes validation and eviction one step in the guarded
   protocol. Kubernetes cleanup after eviction is outside this model. *)
CONSTANTS CheckActive, CheckIdentity, Atomic, CheckCleanup
VARIABLES pod, old, active, candidate, phase
vars == <<pod, old, active, candidate, phase>>

Init ==
    /\ pod = "A" /\ old = TRUE /\ active = FALSE
    /\ candidate = "none" /\ phase = "scan"

Scan ==
    /\ phase = "scan" /\ old /\ ~active
    /\ candidate' = pod /\ phase' = "check"
    /\ UNCHANGED <<pod, old, active>>

Running == phase \in {"scan", "check", "approved"}

Traffic ==
    /\ Running
    /\ \/ /\ ~active /\ active' = TRUE /\ old' = FALSE
       \/ /\ active /\ active' = FALSE /\ UNCHANGED old
       \/ /\ old' = FALSE /\ UNCHANGED active
    /\ UNCHANGED <<pod, candidate, phase>>

Age == /\ Running /\ ~old /\ old' = TRUE /\ UNCHANGED <<pod, active, candidate, phase>>

Replace ==
    /\ Running
    /\ pod = "A" /\ pod' = "B" /\ active' = FALSE /\ old' = FALSE
    /\ UNCHANGED <<candidate, phase>>

Validate ==
    /\ phase = "check"
    /\ phase' = IF old /\ (~CheckActive \/ ~active)
                      /\ (~CheckIdentity \/ candidate = pod)
                 THEN IF Atomic THEN "evicted" ELSE "approved"
                 ELSE "skip"
    /\ UNCHANGED <<pod, old, active, candidate>>

Delete ==
    /\ phase = "approved" /\ phase' = "evicted"
    /\ UNCHANGED <<pod, old, active, candidate>>

(* Delayed cleanup of a failed pod may evict an active entry, but it
   must still refer to the same pod. The candidate is the old event. *)
Cleanup ==
    /\ phase = "check"
    /\ phase' = IF CheckCleanup /\ candidate # pod THEN "skip" ELSE "removed"
    /\ UNCHANGED <<pod, old, active, candidate>>

Next ==
    \/ Scan \/ Traffic \/ Age \/ Replace \/ Validate \/ Delete \/ Cleanup
    \/ /\ ~Running /\ UNCHANGED vars

R1NoBusyEviction == phase = "evicted" => ~active
R2SamePod == phase \in {"evicted", "removed"} => pod = candidate
R3IdleAtEviction == phase = "evicted" => old
=========================================================================
