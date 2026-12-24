------------------------- MODULE idledrain -------------------------
(* An evicted cache entry retains the identity A across label removal,
   a drain grace and one possible transient delete failure. A replacement
   under the same name is already serving when it appears. *)
CONSTANTS GuardPatch, GuardDelete, GuardRetry
VARIABLES phase, live, served, dropped, removed
vars == <<phase,live,served,dropped,removed>>
Init ==
    /\ phase \in {"patch","delete"} /\ live = "A" /\ served = TRUE
    /\ dropped = "none" /\ removed = "none"
Replace ==
    /\ live = "A" /\ phase # "done" /\ live' = "B" /\ served' = TRUE
    /\ UNCHANGED <<phase,dropped,removed>>
Patch ==
    /\ phase = "patch" /\ phase' = "grace"
    /\ IF GuardPatch /\ live # "A" THEN UNCHANGED <<served,dropped>>
       ELSE /\ served' = FALSE /\ dropped' = live
    /\ UNCHANGED <<live,removed>>
Wait ==
    /\ phase = "grace" /\ phase' = "delete"
    /\ UNCHANGED <<live,served,dropped,removed>>
FailOnce ==
    /\ phase = "delete" /\ phase' = "retry"
    /\ UNCHANGED <<live,served,dropped,removed>>
Delete ==
    /\ phase \in {"delete","retry"} /\ phase' = "done"
    /\ IF live = "A" \/ ~(IF phase = "retry" THEN GuardRetry ELSE GuardDelete)
       THEN /\ removed' = live /\ live' = "none" /\ served' = FALSE
       ELSE UNCHANGED <<live,removed,served>>
    /\ UNCHANGED dropped
Next == Replace \/ Patch \/ Wait \/ FailOnce \/ Delete \/ (phase = "done" /\ UNCHANGED vars)
PreserveRouting == dropped # "B" /\ (live = "B" => served)
PreservePod == removed # "B"
RetireTarget == phase = "done" => live # "A"
========================================================================
