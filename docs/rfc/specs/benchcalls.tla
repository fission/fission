---------------------- MODULE benchcalls ----------------------
EXTENDS Integers
(* Pod 1 starts with GET and POST series, pod 2 with GET only.
   Each existing series starts at one. Missing means absent at the
   second read. A new series on pod 1 starts at zero. A cached read
   can miss growth. Process identity includes component and start. *)
CONSTANT Fault
VARIABLES generation, count, phase, result
vars == <<generation, count, phase, result>>
Pods == {1,2}
Old == {"get1", "post1", "get2"}
Missing == -1
Same == \A p \in Pods : generation[p] = "same"
Stable == Same /\ (\A k \in Old : count[k] >= 1)
Value(k) == IF count[k] = Missing THEN 0 ELSE count[k]
Pod1 == Value("get1") + Value("post1") + Value("new1") - 2
Pod2 == Value("get2") - 1
Delta == Pod1 + Pod2
Init ==
    /\ generation \in [Pods -> {"same","replaced","unavailable"}]
    /\ count \in [Old \cup {"new1"} -> Missing..2]
    /\ phase = "before" /\ result = Missing
Measure ==
    /\ phase = "before" /\ phase' = "done"
    /\ result' = CASE Fault = "sum" /\ Delta >= 0 -> Delta
                   [] Fault = "pod" /\ Same /\ Pod1 >= 0 /\ Pod2 >= 0 -> Delta
                   [] Fault = "ignoreNew" /\ Stable -> Delta - Value("new1")
                   [] Fault = "cached" /\ Stable -> 0
                   [] Fault = "omit" -> Missing
                   [] OTHER -> IF Stable THEN Delta ELSE Missing
    /\ UNCHANGED <<generation, count>>
Next == Measure
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Comparable == result # Missing => Stable
Accurate == result # Missing => result = Delta
Complete == phase = "done" /\ Stable => result # Missing
Terminates == <>(phase = "done")
===============================================================
