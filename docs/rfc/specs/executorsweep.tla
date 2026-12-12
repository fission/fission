------------------------- MODULE executorsweep -------------------------
EXTENDS Naturals
(* The list contains two old objects at revision 1. Kubernetes changes
   resourceVersion on every write, even if the UID stays the same.
   Sweep in list order. A conflict must not stop unrelated cleanup. *)
CONSTANTS MatchRevision, MatchUID, ContinueOnConflict
VARIABLES cursor, uid, rev, removed
vars == <<cursor, uid, rev, removed>>
Objects == {1,2}
Init ==
    /\ cursor = 1 /\ removed = {}
    /\ uid = [i \in Objects |-> "old"]
    /\ rev = [i \in Objects |-> 1]
Change(i) ==
    /\ i >= cursor /\ rev[i] = 1
    /\ rev' = [rev EXCEPT ![i] = 2]
    /\ \E u \in {"old","replacement"}: uid' = [uid EXCEPT ![i] = u]
    /\ UNCHANGED <<cursor, removed>>
Sweep ==
    /\ cursor \in Objects
    /\ LET valid == (~MatchRevision \/ rev[cursor] = 1) /\
                    (~MatchUID \/ uid[cursor] = "old")
       IN /\ removed' = IF valid THEN removed \cup {cursor} ELSE removed
          /\ cursor' = IF valid \/ ContinueOnConflict THEN cursor + 1 ELSE 3
    /\ UNCHANGED <<rev,uid>>
Next == Sweep \/ (\E i \in Objects: Change(i)) \/ (cursor = 3 /\ UNCHANGED vars)
PreserveChanges == \A i \in removed: rev[i] = 1
FinishSweep == cursor = 3 => \A i \in Objects: rev[i] = 1 => i \in removed
=========================================================================
