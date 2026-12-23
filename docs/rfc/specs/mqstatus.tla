------------------------- MODULE mqstatus -------------------------
EXTENDS Naturals
\* One delayed subscription result, one ownership transfer or replacement.
\* A successful status update uses the live resource version. A conflict
\* returns to the read step, represented by retrying the guarded action.
CONSTANT Fault
VARIABLES uid, generation, status, reported, pending
vars == <<uid,generation,status,reported,pending>>
Init ==
    /\ uid = 1 /\ generation = 1
    /\ status = "unknown" /\ reported = FALSE /\ pending = TRUE
Change ==
    /\ uid = 1 /\ generation = 1
    /\ \/ (uid' = 2 /\ generation' = 1)
       \/ (uid' = 1 /\ generation' = 2)
    /\ status' = "unknown"
    /\ UNCHANGED <<reported,pending>>
OldResult ==
    /\ pending /\ pending' = FALSE
    /\ LET same == (uid = 1 \/ Fault = "uid") /\ (generation = 1 \/ Fault = "generation")
       IN status' = IF same THEN "old" ELSE status
    /\ UNCHANGED <<uid,generation,reported>>
NewResult ==
    /\ generation = 2 /\ ~reported
    /\ status' \in {"subscribed","failed"} /\ reported' = TRUE
    /\ UNCHANGED <<uid,generation,pending>>
Release ==
    /\ generation = 2
    /\ status' = IF reported /\ Fault # "release" THEN status ELSE "released"
    /\ UNCHANGED <<uid,generation,pending,reported>>
Next == Change \/ OldResult \/ NewResult \/ Release \/ UNCHANGED vars
Current == status = "old" => uid = 1 /\ generation = 1
OwnerWins == reported => status \in {"subscribed","failed"}
===================================================================
