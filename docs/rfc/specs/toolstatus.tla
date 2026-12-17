---------------------------- MODULE toolstatus ----------------------------
(* Owner A withdraws. B is advertised before its cached status update.
   A second contender C can displace B before the retry. Each Function
   can see one conflict from a concurrent status writer. *)
CONSTANTS Retry, Reread
VARIABLES owner, exposed, pending, conflicts, snapshot
vars == <<owner, exposed, pending, conflicts, snapshot>>
Fns == {"B","C"}
Init ==
    /\ owner = "B" /\ exposed = {} /\ pending = {"B"}
    /\ snapshot = {"B"} /\ conflicts = Fns
Displace ==
    /\ owner = "B" /\ owner' = "C"
    /\ pending' = Fns
    /\ snapshot' = (snapshot \cap pending) \cup {"C"}
    /\ UNCHANGED <<exposed, conflicts>>
Conflict(i) ==
    /\ i \in pending \cap conflicts
    /\ conflicts' = conflicts \ {i}
    /\ pending' = IF Retry THEN pending ELSE pending \ {i}
    /\ UNCHANGED <<owner, exposed, snapshot>>
Write(i) ==
    /\ i \in pending /\ pending' = pending \ {i}
    /\ exposed' = IF (IF Reread THEN i = owner ELSE i \in snapshot)
                  THEN exposed \cup {i} ELSE exposed \ {i}
    /\ UNCHANGED <<owner, conflicts, snapshot>>
Next == Displace \/ (\E i \in Fns : Conflict(i) \/ Write(i))
        \/ (pending = {} /\ UNCHANGED vars)
Converged == pending = {} => exposed = {owner}
============================================================================
