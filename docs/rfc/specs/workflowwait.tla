----------------------- MODULE workflowwait -----------------------
EXTENDS Naturals, FiniteSets
\* One machine visits the same Wait twice. Its first timer fired at 2.
\* The queue still holds its lease. A task returned to Wait at 4.
\* One sibling may advance the shared stream without moving this machine.
CONSTANT Fault
VARIABLES head, legacy, leased, pending, armed, endedBy
Old == 0
PreviousFire == 2
Init == /\ head = 4 /\ legacy \in BOOLEAN
        /\ leased = TRUE /\ pending = {} /\ armed = FALSE /\ endedBy = "none"

\* Only the suffix varies. The UID, branch, region, state and attempt
\* are the same. An older checkpoint lacks the last Wait sequence.
Key(fromOldCheckpoint) ==
    CASE Fault = "reuse" -> Old
      [] Fault = "head" -> head
      [] Fault = "restore" /\ fromOldCheckpoint -> Old
      [] OTHER -> PreviousFire

Arm(oldCheckpoint) ==
    /\ endedBy = "none"
    /\ LET key == Key(oldCheckpoint)
       IN pending' = IF leased /\ key = Old THEN pending ELSE pending \cup {key}
    /\ armed' = TRUE
    /\ UNCHANGED <<head, legacy, leased, endedBy>>

Sibling ==
    /\ head = 4 /\ head' = 5
    /\ UNCHANGED <<legacy, leased, pending, armed, endedBy>>

\* The conflict scan starts at 1 or at 0 for a legacy message.
\* Both include the first fire unless the old reader skips that check.
Redeliver ==
    /\ leased
    /\ leased' = FALSE
    /\ LET fromSeq == IF legacy THEN 0 ELSE 1
           seen == fromSeq < PreviousFire /\ ~(legacy /\ Fault = "legacy")
       IN endedBy' = IF seen THEN endedBy ELSE "old"
    /\ UNCHANGED <<head, legacy, pending, armed>>

Deliver(k) ==
    /\ k \in pending /\ endedBy = "none"
    /\ pending' = pending \ {k} /\ endedBy' = "new"
    /\ UNCHANGED <<head, legacy, leased, armed>>

Next == Sibling \/ Redeliver \/ (\E b \in BOOLEAN : Arm(b)) \/ (\E k \in pending : Deliver(k))
W34IndependentWait == (armed /\ endedBy = "none") => pending # {}
W35StableWait == Cardinality(pending) <= 1
W36NoEarlyWake == endedBy # "old"
===================================================================
