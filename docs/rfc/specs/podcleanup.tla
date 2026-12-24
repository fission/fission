-------------------------- MODULE podcleanup --------------------------
(* One namespace/name, queued for UID A at Environment deletion or
   ReplicaSet retirement. A different pod B can reuse the name before
   the worker reads the informer, invalidates the service, or deletes
   the pod. The informer and service index can lag independently.
   Allow one transient API error, within the worker's retry budget. *)
CONSTANTS CarryUID, MatchService, DeleteUID, Retry, RetireGone
VARIABLES phase, live, informer, service, target, failed, removed, evicted
vars == <<phase, live, informer, service, target, failed, removed, evicted>>
Init ==
    /\ phase = "queued" /\ live = "A" /\ informer = "A" /\ service = "A"
    /\ target = "none" /\ failed = FALSE
    /\ removed = "none" /\ evicted = "none"
Replace ==
    /\ live = "A" /\ live' \in {"B","gone"}
    /\ UNCHANGED <<phase,informer,service,target,failed,removed,evicted>>
Refresh ==
    /\ live \in {"B","gone"}
    /\ \/ /\ phase # "cache" /\ informer # live /\ informer' = live /\ UNCHANGED service
       \/ /\ (service = "A" \/ (service = "none" /\ live = "B"))
          /\ service' = IF live = "gone" THEN "none" ELSE live
          /\ UNCHANGED informer
    /\ UNCHANGED <<phase,live,target,failed,removed,evicted>>
Read ==
    /\ phase = "queued"
    /\ target' = IF CarryUID THEN "A" ELSE informer
    /\ phase' = IF RetireGone \/ target' = informer THEN "cache" ELSE "done"
    /\ UNCHANGED <<live,informer,service,failed,removed,evicted>>
Invalidate ==
    /\ phase = "cache" /\ phase' = IF target = informer THEN "delete" ELSE "done"
    /\ IF service # "none" /\ (~MatchService \/ service = target)
       THEN /\ evicted' = service /\ service' = "none"
       ELSE UNCHANGED <<service,evicted>>
    /\ UNCHANGED <<live,informer,target,failed,removed>>
Delete ==
    /\ phase = "delete" /\ phase' = "done"
    /\ IF ~DeleteUID \/ target = live
       THEN /\ removed' = live /\ live' = "none"
       ELSE UNCHANGED <<live,removed>>
    /\ UNCHANGED <<informer,service,target,failed,evicted>>
Transient ==
    /\ phase \in {"queued","delete"} /\ ~failed /\ failed' = TRUE
    /\ phase' = IF Retry THEN "queued" ELSE "done"
    /\ UNCHANGED <<live,informer,service,target,removed,evicted>>
Next ==
    \/ Replace \/ Refresh \/ Read \/ Invalidate \/ Delete \/ Transient
    \/ /\ phase = "done" /\ UNCHANGED vars
KeepTarget == target \in {"none","A"}
KeepPod == removed # "B"
KeepService == evicted # "B"
RetireRoute == phase = "done" => service # "A"
FinishCleanup == phase = "done" => live # "A"
========================================================================
