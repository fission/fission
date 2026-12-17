------------------------- MODULE buildfiles -------------------------
(* Source names are ASCII. A fetch may leave a .tmp sibling. A second
   build can stage its own files between any two cleanup operations.
   Assume distinct attempt IDs, working storage and a 255-byte limit. *)
EXTENDS Naturals
CONSTANTS BoundPrefix, ExactQuery, RemoveTemp, FreshAttempt
VARIABLES size, query, files, stage, concurrent
vars == <<size, query, files, stage, concurrent>>
First == {"srcA", "tmpA"}
Second == IF FreshAttempt THEN {"srcB", "tmpB"} ELSE First
Init ==
    /\ size \in {1, 63, 64, 241, 242, 253}
    /\ query \in {"one", "missing", "duplicate", "nested"}
    /\ files = First /\ stage = "allocate" /\ concurrent = FALSE

Allocate ==
    /\ stage = "allocate" /\ stage' = "start"
    /\ UNCHANGED <<size, query, files, concurrent>>

StartOther ==
    /\ stage # "allocate" /\ ~concurrent
    /\ concurrent' = TRUE /\ files' = files \cup Second
    /\ UNCHANGED <<size, query, stage>>

Parse ==
    /\ stage = "start"
    /\ stage' = IF ExactQuery /\ query # "one" THEN "reject" ELSE "source"
    /\ UNCHANGED <<size, query, files, concurrent>>

DeleteSource ==
    /\ stage = "source"
    /\ files' = IF query = "missing" THEN {} ELSE files \ {"srcA"}
    /\ stage' = "temp"
    /\ UNCHANGED <<size, query, concurrent>>

DeleteTemp ==
    /\ stage = "temp"
    /\ files' = IF RemoveTemp THEN files \ {"tmpA"} ELSE files
    /\ stage' = "done"
    /\ UNCHANGED <<size, query, concurrent>>

Retry ==
    /\ stage \in {"temp", "done"}
    /\ stage' = "start"
    /\ UNCHANGED <<size, query, files, concurrent>>

Next == Allocate \/ StartOther \/ Parse \/ DeleteSource \/ DeleteTemp \/ Retry
SourceLength == IF BoundPrefix THEN (IF size > 63 THEN 63 ELSE size) + 37
                ELSE size + 7
Fits == stage # "allocate" => SourceLength + 4 <= 255 /\ SourceLength + 7 <= 255
Preserved == concurrent => Second \subseteq files
Rejected == query # "one" => First \subseteq files
Clean == stage = "done" => First \cap files = {}
=====================================================================
