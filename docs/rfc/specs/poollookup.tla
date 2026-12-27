--------------------------- MODULE poollookup ---------------------------
(* One lookup competes with earlier work on the serial manager.
   A cancelled caller must be able to leave without any manager step.
   Once the manager has computed a reply it must be able to send it
   without waiting for a departed caller. No bound on API latency. *)
CONSTANTS CancelSend, CancelReceive, Buffered
VARIABLES caller, manager, cancelled
vars == <<caller, manager, cancelled>>

Init == caller = "send" /\ manager = "busy" /\ cancelled = FALSE
Available ==
    /\ manager = "busy"
    /\ manager' = "ready"
    /\ UNCHANGED <<caller, cancelled>>
Accept ==
    /\ manager = "ready" /\ caller = "send"
    /\ manager' = "working" /\ caller' = "receive"
    /\ UNCHANGED cancelled
Finish ==
    /\ manager = "working"
    /\ manager' = "reply"
    /\ UNCHANGED <<caller, cancelled>>
Cancel ==
    /\ ~cancelled /\ caller # "done"
    /\ cancelled' = TRUE
    /\ UNCHANGED <<caller, manager>>
Leave ==
    /\ cancelled
    /\ ((caller = "send" /\ CancelSend) \/ (caller = "receive" /\ CancelReceive))
    /\ caller' = "done"
    /\ UNCHANGED <<manager, cancelled>>
Reply ==
    /\ manager = "reply"
    /\ Buffered \/ caller = "receive"
    /\ manager' = "ready"
    /\ caller' = IF Buffered THEN caller ELSE "done"
    /\ UNCHANGED cancelled
Read ==
    /\ caller = "receive" /\ manager = "ready" /\ Buffered
    /\ caller' = "done"
    /\ UNCHANGED <<manager, cancelled>>
Next == Available \/ Accept \/ Finish \/ Cancel \/ Leave \/ Reply \/ Read

CanLeave == cancelled /\ caller # "done" => ENABLED Leave
CanReply == manager = "reply" => ENABLED Reply
=============================================================================
