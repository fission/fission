--------------------------- MODULE canarystep ---------------------------
(* One decision from a completed metrics query. The resource being written
   is either the trigger, the alias or the rollout status. A concurrent
   writer can act before a fresh read or between read and commit.
   This checks one resource at a time. Kubernetes does not provide a
   transaction across the three resources. *)
CONSTANTS CheckOwner, CheckGeneration, CheckPolicy, CompareRevision
VARIABLES kind, state, observed, phase, applied
vars == <<kind, state, observed, phase, applied>>
Init ==
    /\ kind \in {"trigger", "alias", "status"}
    /\ state = "initial" /\ observed = "initial"
    /\ phase = "read" /\ applied = "none"

Changes == {"replacement", "edited", "metadata", "deleting"}
           \cup CASE kind = "alias" -> {"managed"}
                [] kind = "status" -> {"aborted"}
                [] OTHER -> {}
Change ==
    /\ state = "initial" /\ phase # "done"
    /\ state' \in Changes
    /\ UNCHANGED <<kind, observed, phase, applied>>

Allowed == /\ CheckOwner => state # "replacement"
           /\ CheckGeneration => state # "edited"
           /\ CheckPolicy => state \notin {"managed", "aborted", "deleting"}
Read ==
    /\ phase = "read"
    /\ observed' = state
    /\ phase' = IF Allowed THEN "commit" ELSE "done"
    /\ UNCHANGED <<kind, state, applied>>
Commit ==
    /\ phase = "commit"
    /\ IF CompareRevision /\ observed # state
       THEN /\ phase' = "read" /\ UNCHANGED applied
       ELSE /\ phase' = "done" /\ applied' = state
    /\ UNCHANGED <<kind, state, observed>>
Next == Change \/ Read \/ Commit \/ (phase = "done" /\ UNCHANGED vars)

CurrentDecision == applied \in {"none", "initial", "metadata"}
Progress == phase = "done" /\ state \in {"initial", "metadata"} => applied = state
=========================================================================
