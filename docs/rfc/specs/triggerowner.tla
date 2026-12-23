---------------------------- MODULE triggerowner ----------------------------
(* A missed delete leaves route A when same-name trigger B arrives.
   One stale reconciliation of A may finish after B has been installed.
   A late deletion by UID must not disturb B. *)
CONSTANTS Detect, Retire, CleanIndex, Verify, Guard
VARIABLES routes, edges, stale, event, deleted
vars == <<routes,edges,stale,event,deleted>>
Init ==
    /\ routes = {"A"} /\ edges = routes /\ stale = "start"
    /\ event = FALSE /\ deleted = FALSE
Read ==
    /\ stale = "start"
    /\ stale' = IF event THEN IF Verify THEN "done" ELSE "readB" ELSE "readA"
    /\ UNCHANGED <<routes,edges,event,deleted>>
Finish ==
    /\ stale \in {"readA","readB"} /\ stale' = "done"
    /\ IF Guard /\ event /\ stale = "readA"
       THEN UNCHANGED <<routes,edges>>
       ELSE /\ routes' = {"A"} /\ edges' = routes'
    /\ UNCHANGED <<event,deleted>>
Replace ==
    /\ ~event /\ event' = TRUE
    /\ routes' = IF Detect THEN IF Retire THEN {"B"} ELSE {"A","B"} ELSE routes
    /\ edges' = IF CleanIndex THEN routes' ELSE edges \cup routes'
    /\ UNCHANGED <<stale,deleted>>
DeleteOld ==
    /\ event /\ ~deleted /\ deleted' = TRUE
    /\ routes' = routes \ {"A"} /\ edges' = edges \ {"A"}
    /\ UNCHANGED <<stale,event>>
Next == Read \/ Finish \/ Replace \/ DeleteOld \/ (deleted /\ stale = "done" /\ UNCHANGED vars)
Current == event => routes = {"B"}
Indexed == edges = routes
============================================================================
