------------------------ MODULE kafkaretry ------------------------
EXTENDS Naturals
(* One healthy invocation overlaps a partition with a missing
   response or unavailable output topic. The latter can fail forever.
   No external rebalance. HTTP and producer calls eventually return. *)
CONSTANT Fault
VARIABLES peer, phase, captured, repeated, interrupted, ack
vars == <<peer, phase, captured, repeated, interrupted, ack>>
Init ==
    /\ peer = "running" /\ phase = "invoke"
    /\ captured = FALSE /\ repeated = FALSE
    /\ interrupted = FALSE /\ ack = FALSE
Healthy ==
    /\ peer = "running" /\ peer' = "done"
    /\ UNCHANGED <<phase, captured, repeated, interrupted, ack>>
Invoke ==
    /\ phase = "invoke"
    /\ captured' \in BOOLEAN
    /\ repeated' = (repeated \/ captured)
    /\ phase' = IF captured' THEN "send" ELSE "failed"
    /\ UNCHANGED <<peer, interrupted, ack>>
Send ==
    /\ phase = "send" /\ ack' \in BOOLEAN
    /\ phase' = IF ack' THEN "done" ELSE "failed"
    /\ UNCHANGED <<peer, captured, repeated, interrupted>>
Failure ==
    /\ phase = "failed"
    /\ phase' = IF Fault = "skip" THEN "done" ELSE "wait"
    /\ interrupted' = (interrupted \/ (Fault = "restart" /\ peer = "running"))
    /\ UNCHANGED <<peer, captured, repeated, ack>>
Retry ==
    /\ phase = "wait"
    /\ phase' = IF captured /\ Fault # "reinvoke" THEN "send" ELSE "invoke"
    /\ UNCHANGED <<peer, captured, repeated, interrupted, ack>>
Next == Healthy \/ Invoke \/ Send \/ Failure \/ Retry
Spec == Init /\ [][Next]_vars /\ WF_vars(Healthy)
Independent == ~interrupted
Reuse == ~repeated
Ordered == phase = "done" => ack
PeerProgress == <>(peer = "done")
==================================================================
