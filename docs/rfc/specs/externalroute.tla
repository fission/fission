------------------------ MODULE externalroute ------------------------
(* Cleanup by tenant A after exposure is disabled. An Ingress can
   appear in the watch after a cache miss. A replacement or relabel
   between inspection and deletion must survive the old request.
   A version represents the pair UID and resourceVersion. *)
CONSTANT Fault
VARIABLES live, cached, phase, harmed
vars == <<live,cached,phase,harmed>>
Init ==
    /\ live \in {"absent","A","B","unmanaged"}
    /\ cached \in {"absent",live}
    /\ phase = "check" /\ harmed = FALSE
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
Next == Check \/ Notify \/ Replace \/ Delete
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Preserved == ~harmed
Clean == phase = "done" => live # "A"
Terminates == <>(phase = "done")
======================================================================
