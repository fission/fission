------------------------- MODULE dlqlookup -------------------------
EXTENDS Naturals, FiniteSets
\* Stable dead set, IDs in ascending order. Two pages of two IDs can
\* miss the fifth record when talking to an older store.
CONSTANTS FilterID, VerifyID, PageSize, ScanCap
VARIABLES modern, target, cursor, reads, result
vars == <<modern,target,cursor,reads,result>>
Dead == 1..5
Pending == 0
Absent == 7
Init ==
    /\ modern \in BOOLEAN /\ target \in 1..6
    /\ cursor = 0 /\ reads = 0 /\ result = Pending
Read ==
    /\ result = Pending
    /\ LET page == {id \in Dead : id > cursor /\ id <= cursor + PageSize}
           rows == IF modern /\ FilterID THEN Dead \cap {target} ELSE page
           found == IF VerifyID THEN target \in rows ELSE rows # {}
           last == Cardinality(rows) < PageSize \/ cursor + PageSize >= ScanCap
       IN result' = IF found THEN (IF VerifyID THEN target ELSE CHOOSE i \in rows : TRUE)
                    ELSE IF last THEN Absent ELSE Pending
    /\ reads' = reads + 1 /\ cursor' = cursor + PageSize
    /\ UNCHANGED <<modern,target>>
Next == Read \/ (result # Pending /\ UNCHANGED vars)
Exact == result \in {Pending,Absent} \/ (result = target /\ result \in Dead)
Reachable == (target \in Dead /\ (modern \/ target <= ScanCap)) => result # Absent
Bounded == cursor <= ScanCap /\ (modern => reads <= 1)
====================================================================
