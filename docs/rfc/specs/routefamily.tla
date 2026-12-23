------------------------- MODULE routefamily -------------------------
\* A synced executor with one or two pod addresses. A Service may
\* enable a second family while a check of the first is in flight.
CONSTANTS FollowService, RequireAddress
Families == {"IPv4","IPv6"}
VARIABLES primary, pod, service, slices, snapshot, ready, observed
vars == <<primary,pod,service,slices,snapshot,ready,observed>>
Init ==
    /\ primary \in Families
    /\ pod \in {{primary}, Families}
    /\ service = {primary} /\ slices = {primary}
    /\ snapshot = {} /\ ready = FALSE /\ observed = {}
Expand ==
    /\ service # Families /\ service' = Families
    /\ UNCHANGED <<primary,pod,slices,snapshot,ready,observed>>
Restore ==
    /\ slices # Families /\ slices' = Families
    /\ UNCHANGED <<primary,pod,service,snapshot,ready,observed>>
Read ==
    /\ snapshot = {}
    /\ snapshot' = service
    /\ UNCHANGED <<primary,pod,service,slices,ready,observed>>
Report ==
    /\ snapshot # {}
    /\ LET required == IF FollowService THEN snapshot ELSE pod
       IN ready' = (required \subseteq slices /\ (~RequireAddress \/ required \subseteq pod))
    /\ observed' = snapshot /\ snapshot' = {}
    /\ UNCHANGED <<primary,pod,service,slices>>
Next == Expand \/ Restore \/ Read \/ Report
Spec == Init /\ [][Next]_vars /\ WF_vars(Read) /\ WF_vars(Report)
NoExtra == observed = {primary} => ready
Addressed == ready => observed \subseteq pod
Converged == <>[](observed = service /\ (ready = (service \subseteq (pod \cap slices))))
=====================================================================
