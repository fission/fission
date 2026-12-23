---------------------- MODULE workflowretention ----------------------
EXTENDS Naturals
\* Two sweepers see the same two expired candidates in opposite orders.
\* Equal finish times, MaxCount = 1. One client also holds an old listing
\* for B, which may be replaced while finalizer work is still in flight.
CONSTANT Fault
VARIABLES pending, deleted, owner, late, data, stale
Runs == {"A", "B"}
Init == /\ pending = {1, 2} /\ deleted = {}
        /\ owner = "old" /\ late = FALSE /\ stale = TRUE
        /\ data = {"old"}

Sweep(r) ==
    /\ r \in pending
    /\ pending' = pending \ {r}
    /\ deleted' = deleted \cup {IF Fault = "tie" /\ r = 2 THEN "A" ELSE "B"}
    /\ UNCHANGED <<owner, late, data, stale>>

\* Two controllers can both observe B terminating. One can finish before
\* the other starts deleting KV entries. Both hold B's original UID.
Finalize ==
    /\ owner = "old" /\ "B" \in deleted
    /\ owner' = "absent" /\ late' = TRUE /\ data' = {}
    /\ UNCHANGED <<pending, deleted, stale>>

Recreate ==
    /\ owner = "absent" /\ owner' = "new"
    /\ data' = {"new"}
    /\ UNCHANGED <<pending, deleted, late, stale>>

LateCleanup ==
    /\ late /\ late' = FALSE
    /\ data' = IF Fault = "scope" THEN {} ELSE data \ {"old"}
    /\ UNCHANGED <<pending, deleted, owner, stale>>

\* A stale pre-finalizer listing cannot update a replacement's metadata.
\* Direct name-based cleanup would happen before the UID check.
StaleSweep ==
    /\ stale /\ owner = "new" /\ stale' = FALSE
    /\ data' = IF Fault = "direct" THEN {} ELSE data
    /\ UNCHANGED <<pending, deleted, owner, late>>

Next == (\E r \in pending : Sweep(r)) \/ Finalize \/ Recreate \/ LateCleanup \/ StaleSweep
W27SameSurvivor == deleted # Runs
W28PreserveReplacement == owner = "new" => "new" \in data
======================================================================
