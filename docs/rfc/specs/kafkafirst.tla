------------------------- MODULE kafkafirst -------------------------
EXTENDS Integers
(* A fresh group skips offset 0. An event arrives at offset 1.
   A second can arrive while the handler is busy. Session release
   successfully commits the last mark. A missing mark makes the
   next session recompute OffsetNewest. No crash or retention. *)
CONSTANT Fault
VARIABLES phase, tail, mark, settled, resume
vars == <<phase, tail, mark, settled, resume>>
Missing == -1
First == 1
Init ==
    /\ phase = "receive" /\ tail \in {2, 3}
    /\ mark = Missing /\ settled = FALSE /\ resume = Missing
Receive ==
    /\ phase = "receive" /\ phase' = "invoke"
    /\ mark' = CASE Fault = "omit" -> Missing
                 [] Fault = "advance" -> First + 1
                 [] Fault = "tail" -> tail
                 [] OTHER -> First
    /\ UNCHANGED <<tail, settled, resume>>
Invoke ==
    /\ phase = "invoke" /\ phase' = "release"
    /\ settled' \in BOOLEAN
    /\ mark' = IF settled' THEN First + 1 ELSE mark
    /\ UNCHANGED <<tail, resume>>
Release ==
    /\ phase = "release" /\ phase' = "restart"
    /\ tail' \in tail..3
    /\ UNCHANGED <<mark, settled, resume>>
Restart ==
    /\ phase = "restart" /\ phase' = "done"
    /\ resume' = IF mark = Missing THEN tail ELSE mark
    /\ UNCHANGED <<tail, mark, settled>>
Next == Receive \/ Invoke \/ Release \/ Restart
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Replay == phase = "done" /\ ~settled => resume = First
Progress == phase = "done" /\ settled => resume = First + 1
NoEarlyAck == ~settled => mark \in {Missing, First}
Terminates == <>(phase = "done")
====================================================================
