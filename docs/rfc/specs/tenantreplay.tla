--------------------------- MODULE tenantreplay ---------------------------
(* A staged resource missed its own event before the tenant was active.
   One tenant notification is available. Reads may fail until recovery.
   Removal can race either the retry or an in-flight resource list. *)
CONSTANTS Retry, Recheck, ValidateList
VARIABLES active, available, phase, queued, stale
vars == <<active,available,phase,queued,stale>>
Init ==
    /\ active = TRUE /\ available = FALSE
    /\ phase = "pending" /\ queued = FALSE /\ stale = FALSE
Recover ==
    /\ ~available /\ available' = TRUE
    /\ UNCHANGED <<active,phase,queued,stale>>
Remove ==
    /\ active /\ active' = FALSE
    /\ UNCHANGED <<available,phase,queued,stale>>
Lookup ==
    /\ phase \in {"pending","retry"}
    /\ phase' = IF active \/ (phase = "retry" /\ ~Recheck) THEN "list" ELSE "done"
    /\ stale' = (~active /\ phase' = "list")
    /\ UNCHANGED <<active,available,queued>>
List ==
    /\ phase = "list"
    /\ phase' = IF available \/ ~Retry THEN "done" ELSE "retry"
    /\ queued' = (available /\ (active \/ ~ValidateList))
    /\ stale' = (stale \/ (queued' /\ ~active))
    /\ UNCHANGED <<active,available>>
Step == Lookup \/ List
Next == Recover \/ Remove \/ Step \/ (phase = "done" /\ UNCHANGED vars)
Spec == Init /\ [][Next]_vars /\ WF_vars(Recover) /\ WF_vars(Step)
NoLoss == (active /\ phase = "done") => queued
NoStale == ~stale
Progress == <>(phase = "done")
============================================================================
