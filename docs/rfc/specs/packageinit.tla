------------------------ MODULE packageinit ------------------------
(* A worker observed deployment A with no status. An edit, a client
   writing "none", or a new owner can win before its status write.
   A stale snapshot represents a resourceVersion mismatch. *)
CONSTANT Fault
VARIABLES deployment, status, stale, phase, baseline, harmed, consumer
vars == <<deployment,status,stale,phase,baseline,harmed,consumer>>
Init ==
    /\ deployment = "A" /\ status = "empty" /\ stale = FALSE
    /\ phase = "write" /\ baseline = "" /\ harmed = FALSE
    /\ consumer = "A"
Edit ==
    /\ phase # "done" /\ deployment = "A" /\ deployment' = "B"
    /\ stale' = TRUE
    /\ UNCHANGED <<status,phase,baseline,harmed,consumer>>
Client ==
    /\ phase = "write" /\ status = "empty" /\ status' = "none"
    /\ stale' = TRUE
    /\ UNCHANGED <<deployment,phase,baseline,harmed,consumer>>
Takeover ==
    /\ phase = "write" /\ status # "protected" /\ status' = "protected"
    /\ stale' = TRUE
    /\ UNCHANGED <<deployment,phase,baseline,harmed,consumer>>
Retry ==
    /\ phase = "write" /\ stale /\ Fault # "version"
    /\ stale' = FALSE
    /\ UNCHANGED <<deployment,status,phase,baseline,harmed,consumer>>
Commit ==
    /\ phase = "write" /\ (~stale \/ Fault = "version")
    /\ LET skip == (status = "protected" /\ Fault # "owner" /\ ~stale)
                   \/ (status = "none" /\ Fault = "skip")
       IN /\ baseline' = IF skip THEN "" ELSE IF Fault = "latest" THEN deployment ELSE "A"
          /\ harmed' = (~skip /\ status = "protected")
    /\ phase' = "reconcile"
    /\ UNCHANGED <<deployment,status,stale,consumer>>
Reconcile ==
    /\ phase = "reconcile"
    /\ consumer' = IF status # "protected" /\ baseline # "" /\ baseline # deployment
                   THEN deployment ELSE consumer
    /\ phase' = "done"
    /\ UNCHANGED <<deployment,status,stale,baseline,harmed>>
Next == Edit \/ Client \/ Takeover \/ Retry \/ Commit \/ Reconcile
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
OwnerSafe == ~harmed
FirstEdit == phase = "done" /\ status # "protected" => consumer = deployment
Settles == <>(phase = "done")
====================================================================
