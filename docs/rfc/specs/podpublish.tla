--------------------------- MODULE podpublish ---------------------------
(* A detached worker holds UID A. Exclusive claims start with permission
   to publish. Shared pods are never drained. A retry can follow a lost
   response, including a successful patch whose acknowledgment was lost. *)
CONSTANTS CheckUID, CheckPending, ClearPending, GuardRetry
VARIABLES exclusive, pod, pending, served, drained, phase, wroteOther
vars == <<exclusive,pod,pending,served,drained,phase,wroteOther>>
Init ==
    /\ exclusive \in BOOLEAN /\ pod = "A" /\ pending = exclusive
    /\ served = FALSE /\ drained = FALSE /\ phase = "send" /\ wroteOther = FALSE
Replace ==
    /\ pod = "A" /\ pod' = "B" /\ pending' = TRUE /\ served' = FALSE
    /\ UNCHANGED <<exclusive,drained,phase,wroteOther>>
Drain ==
    /\ exclusive /\ pod = "A" /\ ~drained
    /\ drained' = TRUE /\ served' = FALSE
    /\ pending' = IF ClearPending THEN FALSE ELSE pending
    /\ UNCHANGED <<exclusive,pod,phase,wroteOther>>
Permit == /\ (CheckUID /\ (phase = "send" \/ GuardRetry) => pod = "A")
          /\ ((exclusive /\ CheckPending) => pending)
Publish ==
    /\ phase \in {"send","retry"}
    /\ phase' \in (IF phase = "send" THEN {"retry","done"} ELSE {"done"})
    /\ IF Permit
       THEN /\ served' = TRUE /\ pending' = FALSE
            /\ wroteOther' = (wroteOther \/ pod # "A")
       ELSE UNCHANGED <<served,pending,wroteOther>>
    /\ UNCHANGED <<exclusive,pod,drained>>
Transient ==
    /\ phase = "send" /\ phase' = "retry"
    /\ UNCHANGED <<exclusive,pod,pending,served,drained,wroteOther>>
Next == Replace \/ Drain \/ Publish \/ Transient \/ (phase = "done" /\ UNCHANGED vars)
LeaveReplacement == ~wroteOther
StayDrained == drained /\ pod = "A" => ~served
PublishLive == phase = "done" /\ pod = "A" /\ ~drained => served
========================================================================
