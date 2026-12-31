------------------------- MODULE conditionwait -------------------------
(* A named wait first sees absence or a live object. A second read can
   race one edit, a replacement, deletion, or a delayed pod callback.
   A failed rebuild changes status without advancing generation. *)
CONSTANTS BindUID, CheckDeletion, CheckGeneration, GuardWriter, GuardReader, AwaitCreate
VARIABLES phase, event, want, uid, generation, observed, ready, failed,
          deleting, bound, result, overwritten
vars == <<phase,event,want,uid,generation,observed,ready,failed,
          deleting,bound,result,overwritten>>

Init ==
    /\ phase = "first" /\ event \in {"edit","replace","delete","failure","legacy","ordinary"}
    /\ want \in {"True","False","Unknown"} /\ uid \in {0,1}
    /\ generation = 1 /\ observed = 1 /\ ready = "absent"
    /\ failed = FALSE /\ deleting = FALSE /\ bound = 0
    /\ result = "waiting" /\ overwritten = FALSE

First ==
    /\ phase = "first"
    /\ phase' = IF uid = 0 THEN "create" ELSE "change"
    /\ bound' = uid
    /\ result' = IF uid = 0 /\ ~AwaitCreate THEN "stop" ELSE result
    /\ UNCHANGED <<event,want,uid,generation,observed,ready,failed,deleting,overwritten>>

Create ==
    /\ phase = "create" /\ uid' = 1 /\ phase' = "first"
    /\ UNCHANGED <<event,want,generation,observed,ready,failed,deleting,bound,result,overwritten>>

Change ==
    /\ phase = "change" /\ phase' = "poll"
    /\ uid' = IF event = "replace" THEN 2 ELSE uid
    /\ generation' = IF event = "edit" THEN 2 ELSE generation
    /\ deleting' = (event = "delete")
    /\ failed' = (event \in {"failure","legacy"})
    /\ ready' = CASE event = "failure" -> IF GuardWriter THEN "False" ELSE "True"
                   [] event = "legacy" -> "True"
                   [] OTHER -> want
    /\ overwritten' = (event = "failure" /\ ready' = "True")
    /\ UNCHANGED <<event,want,observed,bound,result>>

Poll ==
    /\ phase = "poll"
    /\ result' = CASE (BindUID /\ bound # uid) \/ (CheckDeletion /\ deleting) -> "stop"
                    [] CheckGeneration /\ observed # generation -> "waiting"
                    [] GuardReader /\ failed /\ ready = "True" -> "waiting"
                    [] ready = want -> "met"
                    [] OTHER -> "waiting"
    /\ phase' = IF result' = "waiting" THEN "refresh" ELSE "done"
    /\ UNCHANGED <<event,want,uid,generation,observed,ready,failed,deleting,bound,overwritten>>

Refresh ==
    /\ phase = "refresh" /\ observed' = generation /\ ready' = want
    /\ failed' = FALSE /\ phase' = "poll"
    /\ UNCHANGED <<event,want,uid,generation,deleting,bound,result,overwritten>>

Work == First \/ Create \/ Change \/ Poll \/ Refresh
Next == Work
Spec == Init /\ [][Next]_vars /\ WF_vars(Work)
Settles == <>(phase = "done")
WaitForCreation == phase = "create" => result = "waiting"
OwnObject == result = "met" => uid = bound /\ ~deleting
Current == result = "met" => observed = generation
KeepFailure == ~overwritten
Consistent == result = "met" => ~(failed /\ ready = "True")
AcceptCurrent == phase = "done" /\ uid = bound /\ ~deleting => result = "met"
========================================================================
