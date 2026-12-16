------------------------ MODULE scalestart ------------------------
EXTENDS Naturals
(* A container spec update preserves replicas. A cold start requests a
   minimum. One status write, scale, replacement or deletion can race
   either operation. Revision is an equality token, not an ordered RV. *)
CONSTANTS ScaleVersion, SpecVersion, CheckMinimum, CheckOwner, CheckReady, SafeExit
VARIABLES op, phase, change, replicas, seen, snapshot, wrong, lost
vars == <<op, phase, change, replicas, seen, snapshot, wrong, lost>>
Original == change \notin {"replace","delete","terminating"}
Present == change # "delete"
Init == /\ op \in {"start","spec"}
        /\ phase = "write" /\ change = "none" /\ seen = "none"
        /\ replicas = IF op = "start" THEN 0 ELSE 1
        /\ snapshot = replicas /\ wrong = FALSE /\ lost = FALSE
Race == /\ phase \in {"write","wait"} /\ change = "none"
        /\ change' \in {"status","scale","replace","delete","terminating"}
        /\ replicas' = CASE change' = "scale" -> 7
                         [] change' = "replace" -> 3
                         [] OTHER -> replicas
        /\ UNCHANGED <<op, phase, seen, snapshot, wrong, lost>>
Write ==
    /\ phase = "write"
    /\ LET guard == IF op = "start" THEN ScaleVersion ELSE SpecVersion
           target == IF op = "start" THEN 2 ELSE snapshot
           conflict == guard /\ seen # change
           apply == Present /\ ~conflict
       IN /\ phase' = IF ~apply THEN "read" ELSE IF op = "start" THEN "wait" ELSE "done"
          /\ replicas' = IF apply THEN target ELSE replicas
          /\ wrong' = (wrong \/ (apply /\ ~Original))
          /\ lost' = (lost \/ (apply /\ change = "scale" /\ target # 7))
    /\ UNCHANGED <<op, change, seen, snapshot>>
Read ==
    /\ phase = "read"
    /\ phase' = CASE ~Present \/ (~Original /\ (CheckOwner \/ op = "spec")) -> "exit"
                  [] op = "start" /\ CheckMinimum /\ replicas >= 2 -> "wait"
                  [] OTHER -> "write"
    /\ seen' = change /\ snapshot' = replicas
    /\ UNCHANGED <<op, change, replicas, wrong, lost>>
Wait ==
    /\ phase = "wait"
    /\ phase' = IF ~Present \/ (CheckReady /\ ~Original) THEN "exit" ELSE "ready"
    /\ UNCHANGED <<op, change, replicas, seen, snapshot, wrong, lost>>
Exit ==
    /\ phase = "exit" /\ phase' = IF SafeExit THEN "conflict" ELSE "cleanup"
    /\ UNCHANGED <<op, change, replicas, seen, snapshot, wrong, lost>>
Next == Race \/ Write \/ Read \/ Wait \/ Exit
PreserveScale == ~lost
Owned == ~wrong
ReadyOwner == phase = "ready" => Original /\ replicas >= 2
NoCleanup == phase # "cleanup"
==================================================================
