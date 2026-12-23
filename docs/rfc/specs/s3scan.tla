------------------------------ MODULE s3scan ------------------------------
(* Two pages, each with one real archive and objects that must survive.
   A sibling shares the configured text prefix. All objects are old.
   Neither archive is referenced, so a successful scan must reap both. *)
CONSTANTS Delimit, ValidateKey, RequireComplete, CancelIO
VARIABLES phase, found, removed, cancelled
vars == <<phase, found, removed, cancelled>>
Archives == {"legacy", "scoped"}
PageOne == {"legacy", "sibling", "folder"}
PageTwo == {"scoped", "notes", "nested"}
Eligible(page) ==
    {k \in page : /\ (~Delimit \/ k # "sibling")
                  /\ (~ValidateKey \/ k \in Archives \cup {"sibling"})}
Init ==
    /\ phase = "first" /\ found = {} /\ removed = {} /\ cancelled = FALSE
Read ==
    /\ phase \in {"first", "second"} /\ ~cancelled
    /\ found' = found \cup Eligible(IF phase = "first" THEN PageOne ELSE PageTwo)
    /\ phase' = IF phase = "first" THEN "second" ELSE "ready"
    /\ UNCHANGED <<removed, cancelled>>
Fail ==
    /\ phase \in {"first", "second"} /\ ~cancelled
    /\ phase' = "failed"
    /\ removed' = IF RequireComplete THEN {} ELSE found
    /\ UNCHANGED <<found, cancelled>>
Cancel ==
    /\ phase \in {"first", "second", "ready"} /\ ~cancelled
    /\ cancelled' = TRUE
    /\ phase' = IF CancelIO \/ phase = "ready" THEN "stopped" ELSE phase
    /\ UNCHANGED <<found, removed>>
Reap ==
    /\ phase = "ready" /\ phase' = "done" /\ removed' = found
    /\ UNCHANGED <<found, cancelled>>
Next == Read \/ Fail \/ Cancel \/ Reap
Directory == "sibling" \notin removed
ArchiveOnly == removed \subseteq Archives
Complete == phase # "done" => removed = {}
Stop == cancelled => phase = "stopped"
ReapBoth == phase = "done" => Archives \subseteq removed
=============================================================================
