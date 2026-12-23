------------------------ MODULE dlqredrive ------------------------
EXTENDS Naturals, FiniteSets
\* Five IDs selected before the first write. Another operator can move
\* any ID first. A missing response does not establish whether a write ran.
CONSTANTS Batch, CountReplies, StopOnError
VARIABLES left, dead, pending, confirmed, reported, stopped, failed
vars == <<left,dead,pending,confirmed,reported,stopped,failed>>
IDs == 1..5
Limit == 2
Init ==
    /\ left = IDs /\ dead = IDs /\ pending = {} /\ confirmed = {}
    /\ reported = 0 /\ stopped = FALSE /\ failed = FALSE
Other(id) ==
    /\ id \in dead /\ dead' = dead \ {id}
    /\ UNCHANGED <<left,pending,confirmed,reported,stopped,failed>>
Send ==
    /\ ~stopped /\ left # {} /\ pending = {}
    /\ pending' = IF Batch THEN {i \in left : i <= 5 - Cardinality(left) + Limit} ELSE left
    /\ left' = left \ pending'
    /\ UNCHANGED <<dead,confirmed,reported,stopped,failed>>
Reply ==
    /\ pending # {}
    /\ dead' = dead \ pending
    /\ confirmed' = confirmed \cup (dead \cap pending)
    /\ reported' = reported + Cardinality(IF CountReplies THEN dead \cap pending ELSE pending)
    /\ pending' = {}
    /\ UNCHANGED <<left,stopped,failed>>
Lost ==
    /\ pending # {} /\ dead' \in {dead,dead \ pending}
    /\ pending' = {} /\ failed' = TRUE /\ stopped' = StopOnError
    /\ UNCHANGED <<left,confirmed,reported>>
Next == Send \/ Reply \/ Lost \/ (\E id \in dead : Other(id))
        \/ ((stopped \/ (left = {} /\ pending = {})) /\ UNCHANGED vars)
Fits == Cardinality(pending) <= Limit
Accurate == reported = Cardinality(confirmed)
NoFurtherWrites == failed => pending = {}
Complete == (~failed /\ left = {} /\ pending = {}) => dead = {}
===================================================================
