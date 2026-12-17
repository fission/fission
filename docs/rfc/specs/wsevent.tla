--------------------------- MODULE wsevent ---------------------------
EXTENDS Naturals
CONSTANTS MatchUID, CheckOrder, DeferEnd, Recheck
VARIABLES latest, seen, held, busy, scanned, removed, fault
vars == <<latest, seen, held, busy, scanned, removed, fault>>

Init == /\ latest = 0 /\ seen = 0 /\ held = FALSE
        /\ busy \in BOOLEAN /\ scanned = FALSE /\ removed = FALSE
        /\ fault = "none"

\* Start (1), end (2) and reconnect (3) can arrive in any order.
\* A replaced pod has the same name but a different UID.
Deliver(current, t) ==
    LET accept == (current \/ ~MatchUID) /\ (t > seen \/ ~CheckOrder)
        start == t # 2
        drop == accept /\ ~start /\ ~DeferEnd
    IN /\ ~removed
       /\ latest' = IF current /\ t > latest THEN t ELSE latest
       /\ seen' = IF accept THEN t ELSE seen
       /\ held' = IF accept THEN start ELSE held
       /\ removed' = drop
       /\ fault' = IF accept /\ ~current THEN "identity"
                   ELSE IF drop /\ busy THEN "busy" ELSE fault
       /\ UNCHANGED <<busy, scanned>>

Scan == /\ ~removed /\ ~held /\ ~busy /\ ~scanned
        /\ scanned' = TRUE
        /\ UNCHANGED <<latest, seen, held, busy, removed, fault>>

Reap == /\ ~removed /\ scanned /\ ~busy /\ (~held \/ ~Recheck)
        /\ removed' = TRUE
        /\ fault' = IF held THEN "hold" ELSE fault
        /\ UNCHANGED <<latest, seen, held, busy, scanned>>

Next == \/ \E current \in BOOLEAN, t \in 1..3 : Deliver(current, t)
        \/ Scan \/ Reap
        \/ /\ ~removed /\ busy' = ~busy
           /\ UNCHANGED <<latest, seen, held, scanned, removed, fault>>
        \/ /\ removed /\ UNCHANGED vars

CurrentPod == fault # "identity"
LatestState == held = (latest \in {1, 3})
NoBusyEviction == fault # "busy"
RecheckHold == fault # "hold"
=====================================================================
