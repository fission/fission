------------------------- MODULE envscope -------------------------
(* A team owns a package and a function that reference the same runtime.
   The CLI checks use at list time. A later edit can race the executor's
   image-change sweep. A failed list can be retried once. *)
CONSTANTS ResolveBuild, ResolveDelete, ResolveWatch, CheckLive, RetryList
VARIABLES ref, phase, live, failed, buildNS, deleted, selected, rolled
vars == <<ref, phase, live, failed, buildNS, deleted, selected, rolled>>
Local == ref \in {"", "team"}
Match(enabled) == ref = "team" \/ (ref = "" /\ enabled)
Init == /\ ref \in {"", "team", "other"}
        /\ phase = "start" /\ live = "original" /\ failed = FALSE
        /\ buildNS = "unset" /\ deleted = FALSE
        /\ selected = FALSE /\ rolled = FALSE
Check == /\ phase = "start"
         /\ buildNS' = IF ~Local THEN "reject" ELSE IF Match(ResolveBuild) THEN "team" ELSE ""
         /\ deleted' = ~Match(ResolveDelete)
         /\ phase' = "list"
         /\ UNCHANGED <<ref, live, failed, selected, rolled>>
Miss == /\ phase = "list" /\ ~failed
        /\ failed' = TRUE
        /\ phase' = IF RetryList THEN "list" ELSE "done"
        /\ UNCHANGED <<ref, live, buildNS, deleted, selected, rolled>>
ListFns == /\ phase = "list"
           /\ selected' = Match(ResolveWatch)
           /\ phase' = "listed"
           /\ UNCHANGED <<ref, live, failed, buildNS, deleted, rolled>>
Edit == /\ phase = "listed"
        /\ live' \in {"repointed", "replaced", "deleting", "otherExecutor"}
        /\ phase' = "edited"
        /\ UNCHANGED <<ref, failed, buildNS, deleted, selected, rolled>>
Refresh == /\ phase \in {"edited", "listed"}
           /\ rolled' = (selected /\ (~CheckLive \/ live = "original"))
           /\ phase' = "done"
           /\ UNCHANGED <<ref, live, failed, buildNS, deleted, selected>>
Next == Check \/ Miss \/ ListFns \/ Edit \/ Refresh
BuildScope == phase # "start" => buildNS = (IF Local THEN "team" ELSE "reject")
InUse == Local => ~deleted
Coverage == phase = "done" /\ Local /\ live = "original" => rolled
Current == rolled => Local /\ live = "original"
====================================================================
