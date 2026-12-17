------------------------- MODULE kafkaready -------------------------
\* A fresh group starts at the high-water mark of each partition.
\* A single publication per partition suffices to witness a missed record.
CONSTANT Fault
Parts == {1, 2}
VARIABLES opened, sent, skipped, ready, timer
vars == <<opened, sent, skipped, ready, timer>>

Init ==
    /\ opened = {} /\ sent = {} /\ skipped = {}
    /\ timer = "running"
    /\ ready = (Fault = "setup")

Open(p) ==
    /\ timer # "stopped"
    /\ p \notin opened
    /\ opened' = opened \cup {p}
    /\ skipped' = IF p \in sent THEN skipped \cup {p} ELSE skipped
    /\ ready' = (ready \/ opened' = Parts \/ Fault = "first")
    /\ UNCHANGED <<sent, timer>>

Publish(p) ==
    /\ ready /\ p \notin sent
    /\ sent' = sent \cup {p}
    /\ UNCHANGED <<opened, skipped, ready, timer>>

Expire ==
    /\ timer = "running" /\ ~ready
    /\ timer' = "expired"
    /\ UNCHANGED <<opened, sent, skipped, ready>>

\* Stop joins the consumer before the manager retries registration.
Abort ==
    /\ timer = "expired" /\ ~ready /\ Fault # "unbounded"
    /\ timer' = "stopped"
    /\ UNCHANGED <<opened, sent, skipped, ready>>

Next ==
    \/ Expire \/ Abort
    \/ /\ timer = "stopped"
       /\ UNCHANGED vars
    \/ \E p \in Parts : Open(p) \/ Publish(p)
    \/ /\ sent = Parts /\ opened = Parts
       /\ UNCHANGED vars

CanAbort == (timer = "expired" /\ ~ready) => ENABLED Abort
NoSkip == skipped = {}
AllReady == ready = (opened = Parts)
====================================================================
