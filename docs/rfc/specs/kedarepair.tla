------------------------- MODULE kedarepair -------------------------
\* After successful setup, one child can disappear without a trigger edit.
\* A scheduled check can race tenant removal or one transient API failure.
CONSTANT Fault
Children == {"deployment", "scaler", "auth"}
VARIABLES present, lost, tenant, queued, failed, touched
vars == <<present, lost, tenant, queued, failed, touched>>

Init ==
    /\ present = Children /\ lost = FALSE
    /\ tenant = TRUE /\ queued = (Fault # "watch")
    /\ failed = FALSE /\ touched = FALSE

Lose ==
    /\ ~lost /\ lost' = TRUE
    /\ \E c \in Children : present' = Children \ {c}
    /\ UNCHANGED <<tenant, queued, failed, touched>>

Offboard ==
    /\ tenant /\ tenant' = FALSE
    /\ UNCHANGED <<present, lost, queued, failed, touched>>

Transient ==
    /\ queued /\ tenant /\ ~failed /\ failed' = TRUE
    /\ queued' = (Fault # "retry")
    /\ UNCHANGED <<present, lost, tenant, touched>>

\* Membership is sampled at the start of each request.
Check ==
    /\ queued
    /\ LET admitted == tenant \/ Fault = "scope"
       IN /\ touched' = (admitted /\ ~tenant)
          /\ queued' = admitted
          /\ present' = IF admitted /\ Fault # "cache" THEN Children ELSE present
    /\ UNCHANGED <<lost, tenant, failed>>

Next == Lose \/ Offboard \/ Transient \/ Check
Spec == Init /\ [][Next]_vars /\ WF_vars(Check)
Scheduled == tenant /\ present # Children => queued
InScope == ~touched
Recovery == (tenant /\ present # Children) ~> (~tenant \/ present = Children)
Quiescence == ~tenant ~> ~queued
=====================================================================
