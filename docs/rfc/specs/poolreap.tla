---------------------------- MODULE poolreap ----------------------------
(* One function generation and one address. ListOldForPool chooses an
   idle candidate. Between list and removal, the executor can admit a
   request, the router can refresh Atime, or another pod can reuse the
   address. "old" means the current Atime passes the idle threshold.
   The cache lock makes validation and eviction one step in the guarded
   protocol. Kubernetes cleanup after eviction is outside this model. *)
CONSTANTS CheckActive, CheckIdentity, Atomic
VARIABLES pod, old, active, candidate, phase
vars == <<pod, old, active, candidate, phase>>

Init ==
    /\ pod = "A" /\ old = TRUE /\ active = FALSE
    /\ candidate = "none" /\ phase = "scan"

Scan ==
    /\ phase = "scan" /\ old /\ ~active
    /\ candidate' = pod /\ phase' = "check"
    /\ UNCHANGED <<pod, old, active>>

Traffic ==
    /\ \/ /\ ~active /\ active' = TRUE /\ old' = FALSE
       \/ /\ active /\ active' = FALSE /\ UNCHANGED old
       \/ /\ old' = FALSE /\ UNCHANGED active
    /\ UNCHANGED <<pod, candidate, phase>>

Age == /\ ~old /\ old' = TRUE /\ UNCHANGED <<pod, active, candidate, phase>>

Replace ==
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

Next ==
    \/ /\ phase \notin {"skip", "evicted"}
       /\ (Scan \/ Traffic \/ Age \/ Replace \/ Validate \/ Delete)
    \/ /\ phase \in {"skip", "evicted"} /\ UNCHANGED vars

R1NoBusyEviction == phase = "evicted" => ~active
R2SamePod == phase = "evicted" => pod = candidate
R3IdleAtEviction == phase = "evicted" => old
=========================================================================
