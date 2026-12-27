--------------------- MODULE deploymentwait ----------------------
EXTENDS Naturals
(* One polling window spans two ticks. A caller may expire earlier,
   at the same instant or later. A read can stall or return just as
   the timer fires. The transport honors request cancellation. *)
CONSTANTS BoundRead, CheckReply, KeepCaller
VARIABLES now, caller, phase
vars == <<now, caller, phase>>
Window == 2
Due == now >= Window \/ now >= caller
Reason == IF now >= caller /\ KeepCaller THEN "caller" ELSE "timeout"
Init == /\ now = 0 /\ caller \in 1..3 /\ phase = "read"

Tick ==
    /\ phase \in {"read","sleep","reply"} /\ now < 3
    /\ now' = now + 1 /\ UNCHANGED <<caller, phase>>

Receive ==
    /\ phase = "read" /\ ~Due
    /\ phase' = "reply" /\ UNCHANGED <<now, caller>>

Finish ==
    /\ phase = "reply"
    /\ phase' \in IF Due /\ CheckReply THEN {Reason} ELSE {"ready","sleep","apiError"}
    /\ UNCHANGED <<now, caller>>

Wake ==
    /\ phase = "sleep"
    /\ phase' = IF Due THEN Reason ELSE "read"
    /\ UNCHANGED <<now, caller>>

Interrupt ==
    /\ phase = "read" /\ Due /\ (BoundRead \/ now >= caller)
    /\ phase' = Reason /\ UNCHANGED <<now, caller>>

Next == Tick \/ Receive \/ Finish \/ Wake \/ Interrupt
ReadBounded == phase = "read" /\ Due => ENABLED Interrupt
NoLateSuccess == phase = "ready" => ~Due
CallerPreserved == phase = "timeout" => now < caller
==================================================================
