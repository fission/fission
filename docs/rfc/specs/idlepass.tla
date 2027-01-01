-------------------------- MODULE idlepass --------------------------
EXTENDS Naturals
(* One strategy tick. IDs 1 and 2 match the strategy, 3 belongs to
   another executor. ListIdle takes a local snapshot. Prepare reads
   live policy once and can fail after allocating partial state.
   A dispatch models calling Reap, not deleting a pod. Per-service
   checks and competing touches are covered separately by idlescale. *)
CONSTANT Fault
VARIABLES cached, listOK, prepareOK, phase, reads, snapshot, dispatched
vars == <<cached, listOK, prepareOK, phase, reads, snapshot, dispatched>>
Candidates == IF listOK THEN cached \cap {1,2} ELSE {}
Expected == IF prepareOK THEN Candidates ELSE {}
Init ==
    /\ cached \in SUBSET {1,2,3}
    /\ listOK \in BOOLEAN /\ prepareOK \in BOOLEAN
    /\ phase = "list" /\ reads = 0 /\ snapshot = FALSE
    /\ dispatched = {}
List ==
    /\ phase = "list"
    /\ phase' = IF Candidates # {} \/ Fault = "eager" THEN "read" ELSE "finish"
    /\ UNCHANGED <<reads, snapshot, dispatched>>
Prepare ==
    /\ phase = "read"
    /\ reads' = reads + 1 /\ snapshot' = TRUE
    /\ phase' = IF prepareOK \/ Fault = "partial" THEN "work" ELSE "finish"
    /\ UNCHANGED dispatched
Work ==
    /\ phase = "work"
    /\ LET todo == (IF Fault = "foreign" THEN cached ELSE Candidates) \ dispatched
       IN IF todo = {}
          THEN /\ phase' = "finish" /\ UNCHANGED dispatched
          ELSE /\ \E i \in todo : dispatched' = dispatched \cup {i}
               /\ phase' = IF Fault = "first" THEN "finish" ELSE "work"
    /\ UNCHANGED <<reads, snapshot>>
Finish ==
    /\ phase = "finish" /\ phase' = "done"
    /\ snapshot' = (snapshot /\ Fault = "retain")
    /\ UNCHANGED <<reads, dispatched>>
Next ==
    /\ (List \/ Prepare \/ Work \/ Finish)
    /\ UNCHANGED <<cached, listOK, prepareOK>>
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Demand == reads <= (IF Candidates = {} THEN 0 ELSE 1)
Authorized == dispatched \subseteq Expected
Complete == phase = "done" => dispatched = Expected
Released == phase = "done" => ~snapshot
Terminates == <>(phase = "done")
=====================================================================
