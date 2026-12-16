-------------------------- MODULE routerexit --------------------------
\* One confirmed admission in a snapshot. Release and address reuse
\* can happen before the status read or before cleanup takes the lock.
CONSTANTS Recover, CheckUID, RequireProof, MatchID
VARIABLES phase, evidence, current, charged
vars == <<phase,evidence,current,charged>>
Init ==
    /\ phase = "snapshot" /\ evidence = "none"
    /\ current = "first" /\ charged = TRUE
Observe ==
    /\ phase = "snapshot" /\ phase' = "observed"
    /\ evidence' \in {"terminal", "otherUID", "running", "unavailable", "partial"}
    /\ UNCHANGED <<current,charged>>
Release ==
    /\ current = "first" /\ phase # "done"
    /\ current' = "empty" /\ charged' = FALSE
    /\ UNCHANGED <<phase,evidence>>
Reuse ==
    /\ current = "empty" /\ phase # "done"
    /\ current' = "next" /\ charged' = TRUE
    /\ UNCHANGED <<phase,evidence>>
Reap ==
    /\ phase = "observed" /\ phase' = "done"
    /\ LET proof == evidence = "terminal"
                    \/ (evidence = "otherUID" /\ ~CheckUID)
                    \/ (evidence \in {"unavailable","partial"} /\ ~RequireProof)
       IN charged' = IF Recover /\ proof /\ (current = "first" \/ ~MatchID)
                     THEN FALSE ELSE charged
    /\ UNCHANGED <<current,evidence>>
Next == Observe \/ Release \/ Reuse \/ Reap \/ (phase = "done" /\ UNCHANGED vars)
NoForeignRelease == (current = "next" \/ (current = "first" /\ evidence # "terminal")) => charged
TerminalRecovered == (phase = "done" /\ evidence = "terminal" /\ current = "first") => ~charged
=========================================================================
