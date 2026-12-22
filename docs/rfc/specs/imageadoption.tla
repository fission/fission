------------------------ MODULE imageadoption ------------------------
(* One idle image Deployment A after restart or a failed idle deletion. The adoption patch
   precedes registration with the pool actor. A request can attach the
   Deployment before registration, or between registration and a scan.
   The actor serializes attachment and scanning. A competing writer can
   replace the Deployment or change its owner between GET and DELETE. *)
CONSTANTS Track, ProtectAttached, GuardWrite, Retry, RetainFailure
VARIABLES phase, live, attached, pending, busy, fresh, failed, effect
vars == <<phase, live, attached, pending, busy, fresh, failed, effect>>
Init ==
    /\ live = "A" /\ attached = FALSE /\ effect = "none"
    /\ \/ /\ phase = "patched" /\ pending = FALSE
          /\ busy \in BOOLEAN /\ fresh = TRUE /\ failed = FALSE
       \/ /\ phase = "detaching" /\ pending = FALSE
          /\ busy = FALSE /\ fresh = FALSE /\ failed = TRUE
Detach ==
    /\ phase = "detaching" /\ phase' = "ready"
    /\ pending' = RetainFailure
    /\ UNCHANGED <<live, attached, busy, fresh, failed, effect>>
Register ==
    /\ phase = "patched" /\ phase' = "ready"
    /\ pending' = Track
    /\ UNCHANGED <<live, attached, busy, fresh, failed, effect>>
Attach ==
    /\ phase \in {"patched","ready"} /\ live = "A" /\ ~attached
    /\ attached' = TRUE
    /\ UNCHANGED <<phase, live, pending, busy, fresh, failed, effect>>
Age ==
    /\ fresh /\ fresh' = FALSE
    /\ UNCHANGED <<phase, live, attached, pending, busy, failed, effect>>
Drain ==
    /\ busy /\ busy' = FALSE
    /\ UNCHANGED <<phase, live, attached, pending, fresh, failed, effect>>
Scan ==
    /\ phase = "ready" /\ ~fresh /\ ~busy
    /\ phase' = IF pending /\ live = "A" /\ ~(ProtectAttached /\ attached)
                 THEN "delete" ELSE "done"
    /\ UNCHANGED <<live, attached, pending, busy, fresh, failed, effect>>
Change ==
    /\ phase \in {"ready","delete"} /\ live = "A"
    /\ live' \in {"replacement","new owner"}
    /\ UNCHANGED <<phase, attached, pending, busy, fresh, failed, effect>>
Transient ==
    /\ phase = "delete" /\ ~failed /\ failed' = TRUE
    /\ phase' = IF Retry THEN "ready" ELSE "done"
    /\ UNCHANGED <<live, attached, pending, busy, fresh, effect>>
Delete ==
    /\ phase = "delete" /\ phase' = "done"
    /\ IF GuardWrite /\ live # "A"
       THEN UNCHANGED <<live, effect>>
       ELSE /\ effect' = live /\ live' = "gone"
    /\ UNCHANGED <<attached, pending, busy, fresh, failed>>
Next == Detach \/ Register \/ Attach \/ Age \/ Drain \/ Scan \/ Change \/ Transient \/ Delete
        \/ (phase = "done" /\ UNCHANGED vars)
ReclaimIdle == (phase = "done" /\ ~attached) => live # "A"
KeepAttached == attached => live # "gone"
KeepForeign == effect \in {"none","A"}
KeepBusy == (busy \/ fresh) => live # "gone"
======================================================================
