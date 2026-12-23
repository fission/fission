--------------------------- MODULE archiveref ---------------------------
(* One old key K in bucket B. The two Package fields can independently
   refer to K, another key, another bucket, or no archive. *)
CONSTANTS ReadSource, ReadDeployment, ReadPath, MatchBucket
VARIABLES source, deployment, phase, kept
vars == <<source, deployment, phase, kept>>
Forms == {"none", "query", "virtual", "path", "otherKey", "otherBucket"}
Init ==
    /\ source \in Forms /\ deployment \in Forms
    /\ phase = "source" /\ kept = FALSE
Recognized(form) ==
    \/ form = "query"
    \/ ReadPath /\ form \in {"virtual","path"}
    \/ ~MatchBucket /\ form = "otherBucket"
Scan ==
    /\ phase \in {"source","deployment"}
    /\ phase' = IF phase = "source" THEN "deployment" ELSE "done"
    /\ kept' = (kept \/ IF phase = "source"
                         THEN ReadSource /\ Recognized(source)
                         ELSE ReadDeployment /\ Recognized(deployment))
    /\ UNCHANGED <<source,deployment>>
Next == Scan
Live == {source,deployment} \cap {"query","virtual","path"} # {}
Preserve == phase = "done" /\ Live => kept
RemoveOrphan == phase = "done" /\ ~Live => ~kept
=============================================================================
