------------------------- MODULE kedachild -------------------------
\* A single child name shared by successive trigger UIDs. Each ID is
\* a distinct child identity and revision. A changed owner can also
\* denote a resourceVersion change without a UID change.
CONSTANT Fault
VARIABLES child, phase, foreignWrite, acceptedStale
vars == <<child, phase, foreignWrite, acceptedStale>>
Init ==
    /\ child \in {"old", "own", "absent"}
    /\ phase \in {"ensure", "cleanup"}
    /\ foreignWrite = FALSE /\ acceptedStale = FALSE

Collect ==
    /\ child = "old" /\ child' = "absent"
    /\ UNCHANGED <<phase, foreignWrite, acceptedStale>>

Ensure ==
    /\ phase = "ensure"
    /\ child # "old" \/ Fault = "exists"
    /\ acceptedStale' = (child = "old")
    /\ child' = IF child = "absent" THEN "own" ELSE child
    /\ phase' = "done"
    /\ UNCHANGED foreignWrite

Read ==
    /\ phase = "cleanup"
    /\ phase' = IF child = "own" \/ (Fault = "owner" /\ child = "old")
                THEN "delete" ELSE "done"
    /\ UNCHANGED <<child, foreignWrite, acceptedStale>>

Replace ==
    /\ phase = "delete" /\ child = "own"
    /\ child' = "other"
    /\ UNCHANGED <<phase, foreignWrite, acceptedStale>>

Delete ==
    /\ phase = "delete"
    /\ LET allowed == child # "other" \/ Fault = "revision"
       IN /\ child' = IF allowed THEN "absent" ELSE child
          /\ foreignWrite' = (allowed /\ child \in {"old","other"})
    /\ phase' = "done"
    /\ UNCHANGED acceptedStale

Next == Ensure \/ Collect \/ Read \/ Replace \/ Delete
        \/ (phase = "done" /\ UNCHANGED vars)
CurrentOwner == ~acceptedStale
SafeDelete == ~foreignWrite
====================================================================
