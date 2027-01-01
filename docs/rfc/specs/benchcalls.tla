---------------------- MODULE benchcalls ----------------------
EXTENDS Integers
(* Two pods start at one request each. A restart can be hidden by
   another pod's growth. A cached observation can miss both changes.
   Direct reads assume monotonically increasing process counters. *)
CONSTANT Fault
VARIABLES generation, count, phase, result
vars == <<generation, count, phase, result>>
Pods == {1,2}
Missing == -1
Stable == \A p \in Pods : generation[p] = "same" /\ count[p] >= 1
Delta == count[1] + count[2] - 2
Init ==
    /\ generation \in [Pods -> {"same","replaced","unavailable"}]
    /\ count \in [Pods -> 0..3]
    /\ phase = "before" /\ result = Missing
Measure ==
    /\ phase = "before" /\ phase' = "done"
    /\ result' = CASE Fault = "sum" /\ Delta >= 0 -> Delta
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
