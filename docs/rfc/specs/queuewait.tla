------------------------- MODULE queuewait -------------------------
EXTENDS Naturals
\* One operation waits for a connection. Lease can wait while reading
\* the batch and Nack can wait for the delivery row lock.
\* Time starts at request arrival. One tick is the requested delay.
CONSTANT Early
VARIABLES op, readyAt, phase, now, selected, deadline, written, acquired
vars == <<op,readyAt,phase,now,selected,deadline,written,acquired>>
Init ==
    /\ op \in {"lease","enqueue","nack"}
    /\ readyAt \in 0..2
    /\ phase = "waiting" /\ now = 0
    /\ selected = FALSE /\ deadline = 0 /\ written = 0 /\ acquired = 0
Tick ==
    /\ phase # "done" /\ now < 3
    /\ now' = now + 1
    /\ UNCHANGED <<op,readyAt,phase,selected,deadline,written,acquired>>
Acquire ==
    /\ phase = "waiting"
    /\ acquired' = now
    /\ selected' = (op # "lease" \/ readyAt <= (IF Early = "lookup" THEN 0 ELSE now))
    /\ phase' = IF selected' THEN "writing" ELSE "done"
    /\ UNCHANGED <<op,readyAt,now,deadline,written>>
Write ==
    /\ phase = "writing"
    /\ deadline' = 1 + CASE Early = op -> 0
                            [] Early = "row" /\ op = "nack" -> acquired
                            [] OTHER -> now
    /\ written' = now /\ phase' = "done"
    /\ UNCHANGED <<op,readyAt,now,selected,acquired>>
Next == Tick \/ Acquire \/ Write \/ (phase = "done" /\ UNCHANGED vars)
Visible == (phase = "done" /\ ~selected) => readyAt > now
FullWindow == (phase = "done" /\ selected) => deadline = written + 1
=====================================================================
