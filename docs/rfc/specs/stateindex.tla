-------------------------- MODULE stateindex --------------------------
EXTENDS Naturals
CONSTANT Fault
\* Two workers, one cached claim and a newer queued keyspace change.
\* 0 means absent, 1 is the cached keyspace and 2 is the replacement.
VARIABLES reading, index, ready, applied
Init == /\ reading = {} /\ index = 0 /\ ready = FALSE /\ applied = FALSE

Begin(w) == /\ ~ready /\ w \notin reading
            /\ (reading = {} \/ Fault = "parallel")
            /\ reading' = reading \cup {w}
            /\ UNCHANGED <<index, ready, applied>>

Snapshot(w, ok) ==
    /\ w \in reading
    /\ reading' = reading \ {w}
    /\ ready' = (ready \/ ok \/ Fault = "failed")
    /\ index' = IF ok THEN 1 ELSE index
    /\ UNCHANGED applied

Reconcile == /\ ~applied /\ (ready \/ Fault = "early")
             /\ applied' = TRUE /\ index' = 2
             /\ UNCHANGED <<reading, ready>>

ManagerStarted == /\ Fault = "manager" /\ ~ready /\ ready' = TRUE
                  /\ UNCHANGED <<reading, index, applied>>

Next == ManagerStarted \/ Reconcile
        \/ (\E w \in {1,2} : Begin(w) \/ Snapshot(w, TRUE) \/ Snapshot(w, FALSE))
        \/ UNCHANGED <<reading, index, ready, applied>>

ReadyHasClaim == ready => index # 0
KeepNewerClaim == applied => index = 2
=======================================================================
