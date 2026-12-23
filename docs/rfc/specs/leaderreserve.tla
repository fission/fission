------------------------- MODULE leaderreserve -------------------------
EXTENDS Naturals, FiniteSets

(* One executor and one function. Both pool cache misses and explicit
   capacity requests reserve under the cache mutex before the dispatch
   gate. A request that bypasses admission has no reservation. Model one
   reserved request and a second request that may reserve or bypass.
   A successful publish consumes its pending slot in SetSvcValue.
   Leadership is checked at dispatch only, not during specialization. *)
CONSTANTS ReleaseOnReject, CheckOwnership
Callers == {"first", "second"}
VARIABLES leader, stage, owners, pending
vars == <<leader, stage, owners, pending>>

Init ==
    /\ leader = TRUE /\ stage = [r \in Callers |-> "new"]
    /\ owners = {} /\ pending = 0

Enter(r, reserve) ==
    /\ stage[r] = "new"
    /\ reserve \/ r = "second"
    /\ stage' = [stage EXCEPT ![r] = "gate"]
    /\ owners' = IF reserve THEN owners \cup {r} ELSE owners
    /\ pending' = IF reserve THEN pending + 1 ELSE pending
    /\ UNCHANGED leader

LoseLeadership ==
    /\ leader /\ leader' = FALSE
    /\ UNCHANGED <<stage, owners, pending>>

Dispatch(r) ==
    /\ stage[r] = "gate" /\ leader
    /\ stage' = [stage EXCEPT ![r] = "running"]
    /\ UNCHANGED <<leader, owners, pending>>

(* Cleanup or publication. The counter floors at zero, which alone cannot
   protect another caller against an unowned decrement. *)
Finish(r) ==
    /\ stage[r] = "running" \/ (stage[r] = "gate" /\ ~leader)
    /\ stage' = [stage EXCEPT ![r] = "done"]
    /\ owners' = owners \ {r}
    /\ pending' = IF (stage[r] = "running" \/ ReleaseOnReject)
                     /\ (r \in owners \/ ~CheckOwnership) /\ pending > 0
                  THEN pending - 1 ELSE pending
    /\ UNCHANGED leader

Next ==
    \/ LoseLeadership
    \/ \E r \in Callers : Enter(r, TRUE) \/ Enter(r, FALSE) \/ Dispatch(r) \/ Finish(r)
    \/ (\A r \in Callers : stage[r] = "done") /\ UNCHANGED vars

L1NoLeak == pending <= Cardinality(owners)
L2NoForeignRelease == pending >= Cardinality(owners)
=========================================================================
