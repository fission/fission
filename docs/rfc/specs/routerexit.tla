-------------------------- MODULE routerexit --------------------------
\* One confirmed admission in a snapshot. Release and address reuse
\* can happen before the status read or before cleanup takes the lock.
CONSTANTS Recover, CheckUID, RequireProof, MatchID, Restart, CompareProcess, RequireMarker
VARIABLES phase, evidence, current, charged, marker, stopped
vars == <<phase,evidence,current,charged,marker,stopped>>
Init ==
    /\ phase = "snapshot" /\ evidence = "none"
    /\ marker \in {"old","live",""} /\ stopped = ""
    /\ current = "first" /\ charged = TRUE
Observe ==
    /\ phase = "snapshot" /\ phase' = "observed"
    /\ evidence' \in {"terminal", "otherUID", "running", "unavailable", "partial", "restart"}
    /\ stopped' \in (IF evidence' = "restart" THEN {"old",""} ELSE {""})
    /\ UNCHANGED <<current,charged,marker>>
Release ==
    /\ current = "first" /\ phase # "done"
    /\ current' = "empty" /\ charged' = FALSE
    /\ UNCHANGED <<phase,evidence,marker,stopped>>
Reuse ==
    /\ current = "empty" /\ phase # "done"
    /\ current' = "next" /\ charged' = TRUE
    /\ UNCHANGED <<phase,evidence,marker,stopped>>
ExactExit == evidence = "restart" /\ marker # "" /\ marker = stopped
Reap ==
    /\ phase = "observed" /\ phase' = "done"
    /\ LET proof == evidence = "terminal"
                    \/ (Restart /\ evidence = "restart"
                        /\ (marker # "" \/ ~RequireMarker)
                        /\ (marker = stopped \/ ~CompareProcess))
                    \/ (evidence = "otherUID" /\ ~CheckUID)
                    \/ (evidence \in {"unavailable","partial"} /\ ~RequireProof)
       IN charged' = IF Recover /\ proof /\ (current = "first" \/ ~MatchID)
                     THEN FALSE ELSE charged
    /\ UNCHANGED <<current,evidence,marker,stopped>>
Next == Observe \/ Release \/ Reuse \/ Reap \/ (phase = "done" /\ UNCHANGED vars)
NoForeignRelease == (current = "next" \/ (current = "first" /\ evidence # "terminal" /\ ~ExactExit)) => charged
RestartRecovered == (phase = "done" /\ ExactExit /\ current = "first") => ~charged
TerminalRecovered == (phase = "done" /\ evidence = "terminal" /\ current = "first") => ~charged
=========================================================================
