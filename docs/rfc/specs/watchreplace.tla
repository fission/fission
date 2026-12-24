---------------------- MODULE watchreplace ----------------------
EXTENDS Naturals
\* A relist presents one update, including a possible same-name replacement.
\* All generations and content hashes match. Packages may already be ready.
CONSTANT Fault
VARIABLES kind, change, ready, member, handled, queued
Init == /\ kind \in {"run", "build", "publish", "version"}
        /\ change \in {"replace", "deleteStart", "status"}
        /\ ready \in BOOLEAN /\ member \in BOOLEAN
        /\ handled = FALSE /\ queued = FALSE

Filter ==
    /\ ~handled /\ handled' = TRUE
    /\ LET replaced == change = "replace" /\ Fault # kind
           runDelete == kind = "run" /\ change = "deleteStart" /\ Fault # "finalizer"
           match == IF kind = "publish" THEN replaced /\ ready ELSE replaced \/ runDelete
       IN queued' = ((member \/ Fault = "tenant") /\ (match \/ Fault = "all"))
    /\ UNCHANGED <<kind, change, ready, member>>

Next == Filter
ObserveCreation == (handled /\ member /\ change = "replace" /\ (kind # "publish" \/ ready)) => queued
ObserveDeletion == (handled /\ member /\ kind = "run" /\ change = "deleteStart") => queued
Scoped == queued => member
Quiet == queued => (change # "status" /\ (kind # "publish" \/ ready))
==================================================================
