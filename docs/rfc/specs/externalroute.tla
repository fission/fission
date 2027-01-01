------------------------ MODULE externalroute ------------------------
(* Cleanup by tenant A after exposure is disabled. An Ingress or HTTPRoute can
   appear in the watch after a cache miss. A replacement or relabel
   between inspection and deletion must survive the old request.
   A version represents the pair UID and resourceVersion. *)
CONSTANT Fault
VARIABLES live, cached, phase, harmed
vars == <<live,cached,phase,harmed>>
Init ==
    /\ live \in {"absent","A","B","unmanaged"}
    /\ cached \in {"absent",live}
    /\ phase \in IF cached = "absent" THEN {"check","missingAPI"} ELSE {"check"}
    /\ harmed = FALSE
(* During API absence, live denotes the object visible on eventual
   installation. The initial list must replay its owner. *)
Install ==
    /\ phase = "missingAPI"
    /\ phase' = IF Fault = "replay" THEN "done" ELSE "notify"
    /\ UNCHANGED <<live,cached,harmed>>
Check ==
    /\ phase = "check"
    /\ phase' = CASE cached = "absent" /\ live # "absent" /\ Fault # "miss" -> "notify"
                  [] cached = "A" \/ (Fault = "name" /\ cached # "absent") -> "delete"
                  [] OTHER -> "done"
    /\ UNCHANGED <<live,cached,harmed>>
Notify ==
    /\ phase = "notify" /\ cached' = live /\ phase' = "check"
    /\ UNCHANGED <<live,harmed>>
Replace ==
    /\ phase = "delete" /\ live = "A" /\ live' = "B"
    /\ UNCHANGED <<cached,phase,harmed>>
Delete ==
    /\ phase = "delete" /\ phase' = "done"
    /\ LET allowed == cached = live \/ Fault = "unguarded"
       IN /\ live' = IF allowed THEN "absent" ELSE live
          /\ harmed' = allowed /\ live # "A"
    /\ UNCHANGED cached
Next == Install \/ Check \/ Notify \/ Replace \/ Delete
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Preserved == ~harmed
Clean == phase = "done" => live # "A"
Terminates == <>(phase = "done")
======================================================================
