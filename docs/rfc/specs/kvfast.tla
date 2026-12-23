------------------------- MODULE kvfast -------------------------
EXTENDS Naturals
\* A write with no new TTL first tries one guarded SQL statement.
\* An independent writer may replace the row before either statement.
CONSTANT Fault
AnyVersion == 3 \* Outside the modeled version range.
VARIABLES phase, expected, row, result, reference
vars == <<phase,expected,row,result,reference>>
Rows == {"absent","expired","ttl","permanent"}
Version(r) == IF r \in {"absent","expired"} THEN 0 ELSE 1
Spec(r) == IF expected \in {AnyVersion,Version(r)} THEN Version(r) + 1 ELSE 0
Init ==
    /\ phase = "try"
    /\ expected \in {AnyVersion,0,1,2}
    /\ row \in Rows
    /\ result = 0 /\ reference = 0
Replace ==
    /\ phase # "done"
    /\ row' \in Rows
    /\ UNCHANGED <<phase,expected,result,reference>>
Try ==
    /\ phase = "try"
    /\ LET insert == row = "absent" /\ expected \in {AnyVersion,0}
           update == (row = "permanent" \/ (Fault = "expiry" /\ row = "expired"))
                     /\ (expected \in {AnyVersion,1} \/ Fault = "version")
       IN /\ phase' = IF insert \/ update THEN "done" ELSE "fallback"
          /\ result' = CASE insert -> 1 [] update -> 2 [] OTHER -> 0
          /\ reference' = Spec(row)
    /\ UNCHANGED <<row,expected>>
Fallback ==
    /\ phase = "fallback"
    /\ phase' = "done"
    /\ result' = IF Fault = "stale" THEN reference ELSE Spec(row)
    /\ reference' = Spec(row)
    /\ UNCHANGED <<row,expected>>
Next == Replace \/ Try \/ Fallback \/ (phase = "done" /\ UNCHANGED vars)
Equivalent == phase = "done" => result = reference
==================================================================
