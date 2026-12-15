--------------------------- MODULE snapshotrefs ---------------------------
(* The live Function does not mount the changed object. Its previous
   snapshot can still have a serving pod. The event can be retried. *)
CONSTANTS Lookup, VerifyOwner, FilterGeneration
VARIABLES owner, matches, available, phase, warm
vars == <<owner, matches, available, phase, warm>>
Init ==
    /\ owner \in BOOLEAN /\ matches \in BOOLEAN /\ available \in BOOLEAN
    /\ phase = "lookup" /\ warm = {"live", "snapshot"}
Read ==
    /\ phase = "lookup"
    /\ phase' = IF ~available THEN "retry"
                ELSE IF Lookup /\ matches /\ (owner \/ ~VerifyOwner)
                     THEN "refresh" ELSE "done"
    /\ UNCHANGED <<owner, matches, available, warm>>
Retry ==
    /\ phase = "retry" /\ phase' = "lookup" /\ available' = TRUE
    /\ UNCHANGED <<owner, matches, warm>>
Refresh ==
    /\ phase = "refresh" /\ phase' = "done"
    /\ warm' = IF FilterGeneration THEN warm \ {"snapshot"} ELSE {}
    /\ UNCHANGED <<owner, matches, available>>
Next == Read \/ Retry \/ Refresh
Updated == phase = "done" /\ matches /\ owner => "snapshot" \notin warm
Owner == (~owner \/ ~matches) => "snapshot" \in warm
Scoped == "live" \in warm
============================================================================
