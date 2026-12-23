------------------------ MODULE createrollback ------------------------
(* One failed specialization, with one possible replacement between
   scheduling rollback and sending a delete. UIDs are local to each kind.
   The HPA is the last operation, so no failed attempt owns an HPA. *)
CONSTANTS RecordCreates, MatchUID, IndependentContext
Kinds == {"svc","deployment","hpa"}
VARIABLES live, owned, pending, phase, cancelled, replaced
vars == <<live,owned,pending,phase,cancelled,replaced>>
Init ==
    /\ owned \in SUBSET {"svc","deployment"}
    /\ live = [k \in Kinds |-> IF k \in owned THEN "ours" ELSE "prior"]
    /\ phase = "failed" /\ pending = {}
    /\ cancelled \in BOOLEAN /\ replaced = {}
Schedule ==
    /\ phase = "failed"
    /\ pending' = IF cancelled /\ ~IndependentContext THEN {}
                  ELSE IF RecordCreates THEN owned ELSE Kinds
    /\ phase' = "queued"
    /\ UNCHANGED <<live,owned,cancelled,replaced>>
Replace ==
    /\ phase = "queued"
    /\ \E k \in Kinds : /\ replaced' = {k}
                      /\ live' = [live EXCEPT ![k] = "replacement"]
    /\ phase' = "running"
    /\ UNCHANGED <<owned,pending,cancelled>>
Delete ==
    /\ phase \in {"queued","running"}
    /\ \E k \in pending :
        /\ live' = IF MatchUID /\ k \in owned /\ live[k] # "ours"
                   THEN live ELSE [live EXCEPT ![k] = "gone"]
        /\ pending' = pending \ {k}
    /\ phase' = "running"
    /\ UNCHANGED <<owned,cancelled,replaced>>
Next == Schedule \/ Replace \/ Delete
OwnsDeletes == pending \subseteq owned
PreserveReplacement == \A k \in replaced : live[k] = "replacement"
FinishCleanup == phase # "failed" /\ pending = {} => \A k \in owned : live[k] # "ours"
====================================================================
