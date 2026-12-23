----------------------------- MODULE kafkaack -----------------------------
EXTENDS Naturals
(* Two consecutive records on a single Kafka partition. Marking the next
   offset covers every earlier record. A failed output requires redelivery.
   A lost commit may cause replay even after successful publication. *)
CONSTANTS RequireAck, StopOnFailure, CheckCancel, CheckClosed
VARIABLES position, marked, settled, phase, stopped, late, panic
vars == <<position, marked, settled, phase, stopped, late, panic>>
Init ==
    /\ position = 0 /\ marked = 0 /\ settled = {}
    /\ phase = "poll" /\ stopped = FALSE /\ late = FALSE /\ panic = FALSE
Receive ==
    /\ phase = "poll" /\ position < 2 /\ ~stopped
    /\ phase' = "invoke"
    /\ UNCHANGED <<position, marked, settled, stopped, late, panic>>
Close ==
    /\ phase = "poll" /\ ~stopped /\ stopped' = TRUE
    /\ panic' = ~CheckClosed /\ UNCHANGED late
    /\ UNCHANGED <<position, marked, settled, phase>>
Cancel ==
    /\ ~stopped /\ stopped' = TRUE
    /\ UNCHANGED <<position, marked, settled, phase, late, panic>>
Complete ==
    /\ phase = "invoke" /\ ~stopped /\ phase' = "mark"
    /\ settled' = settled \cup {position}
    /\ UNCHANGED <<position, marked, stopped, late, panic>>
Fail ==
    /\ phase = "invoke" /\ ~stopped
    /\ phase' = IF RequireAck THEN "poll" ELSE "mark"
    /\ stopped' = (RequireAck /\ StopOnFailure)
    /\ position' = IF RequireAck /\ ~StopOnFailure THEN position + 1 ELSE position
    /\ UNCHANGED <<marked, settled, late, panic>>
Mark ==
    /\ phase = "mark" /\ (~stopped \/ ~CheckCancel)
    /\ marked' = position + 1 /\ position' = marked' /\ phase' = "poll"
    /\ late' = stopped /\ UNCHANGED <<settled, stopped, panic>>
Restart ==
    /\ stopped /\ ~panic /\ stopped' = FALSE /\ phase' = "poll"
    /\ position' \in 0..marked /\ marked' = position'
    /\ UNCHANGED <<settled, late, panic>>
Next == Receive \/ Close \/ Cancel \/ Complete \/ Fail \/ Mark \/ Restart
Prefix == \A n \in 1..marked : (n - 1) \in settled
SafeClose == ~panic
NoLateMark == ~late
Spec == Init /\ [][Next]_vars
============================================================================
