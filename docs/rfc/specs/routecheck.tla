------------------------- MODULE routecheck -------------------------
\* Start from a successful dual-stack probe. Either family may stall.
\* The healthy request completes within one interval. Recovery only
\* helps new calls, not requests already stuck in the transport.
CONSTANTS Deadline, Parallel, Retry
VARIABLES slow, phase, checked, ready, available
vars == <<slow, phase, checked, ready, available>>
Families == {"IPv4","IPv6"}
Init ==
    /\ slow \in Families /\ phase = "checking"
    /\ checked = {} /\ ready = TRUE /\ available = FALSE
CheckHealthy ==
    /\ phase = "checking" /\ checked = {} /\ Parallel
    /\ checked' = Families \ {slow}
    /\ UNCHANGED <<slow, phase, ready, available>>
Expire ==
    /\ phase = "checking" /\ (checked # {} \/ ~Parallel)
    /\ phase' = "expired"
    /\ ready' = IF Deadline THEN FALSE ELSE ready
    /\ UNCHANGED <<slow, checked, available>>
Recover ==
    /\ ~available /\ available' = TRUE
    /\ UNCHANGED <<slow, phase, checked, ready>>
NextRound ==
    /\ phase = "expired" /\ Deadline /\ Retry
    /\ phase' = IF available THEN "done" ELSE "checking"
    /\ checked' = IF available THEN Families ELSE {}
    /\ ready' = available
    /\ UNCHANGED <<slow, available>>
Step == CheckHealthy \/ Expire \/ NextRound
Next == Recover \/ Step \/ (phase = "done" /\ UNCHANGED vars)
Spec == Init /\ [][Next]_vars /\ WF_vars(Recover) /\ WF_vars(Step)
NoStale == phase = "expired" => ~ready
Isolated == phase = "expired" => Families \ {slow} = checked
RetryScheduled == phase = "expired" => ENABLED NextRound
Restored == <>(phase = "done" /\ ready /\ checked = Families)
=====================================================================
