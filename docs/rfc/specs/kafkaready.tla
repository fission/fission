------------------------- MODULE kafkaready -------------------------
\* A fresh group starts at the high-water mark of each partition.
\* A single publication per partition suffices to witness a missed record.
CONSTANT Fault
Parts == {1, 2}
VARIABLES opened, sent, skipped, ready
vars == <<opened, sent, skipped, ready>>

Init ==
    /\ opened = {} /\ sent = {} /\ skipped = {}
    /\ ready = (Fault = "setup")

Open(p) ==
    /\ p \notin opened
    /\ opened' = opened \cup {p}
    /\ skipped' = IF p \in sent THEN skipped \cup {p} ELSE skipped
    /\ ready' = (ready \/ opened' = Parts \/ Fault = "first")
    /\ UNCHANGED sent

Publish(p) ==
    /\ ready /\ p \notin sent
    /\ sent' = sent \cup {p}
    /\ UNCHANGED <<opened, skipped, ready>>

Next ==
    \/ \E p \in Parts : Open(p) \/ Publish(p)
    \/ /\ sent = Parts /\ opened = Parts
       /\ UNCHANGED vars

NoSkip == skipped = {}
AllReady == ready = (opened = Parts)
====================================================================
