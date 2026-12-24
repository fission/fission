------------------------- MODULE claimcleanup -------------------------
(* One claimed pod A. A failed specialization starts detached cleanup.
   Istio instead retires an observed target before making another claim.
   One transient failure or ambiguous acknowledgment is in scope. *)
CONSTANTS GuardDelete, GuardRetry, Retry, FailClosed
VARIABLES mode, live, phase, lost, removed, nextClaim
vars == <<mode,live,phase,lost,removed,nextClaim>>
Init ==
    /\ mode \in {"failed","istio"} /\ live = "A" /\ phase = "first"
    /\ lost = FALSE /\ removed = "none" /\ nextClaim = FALSE
Replace ==
    /\ phase # "done" /\ live # "B" /\ live' = "B"
    /\ UNCHANGED <<phase,mode,lost,removed,nextClaim>>
Transient ==
    /\ phase = "first"
    /\ phase' = IF Retry THEN "retry" ELSE "done"
    /\ UNCHANGED <<mode,live,lost,removed,nextClaim>>
LostReply ==
    /\ phase = "first" /\ live = "A"
    /\ lost' = TRUE /\ live' = "none" /\ removed' = "A"
    /\ phase' = IF Retry THEN "retry" ELSE "done"
    /\ UNCHANGED <<mode,nextClaim>>
Delete ==
    /\ phase # "done" /\ phase' = "done"
    /\ LET guarded == IF phase = "first" THEN GuardDelete ELSE GuardRetry
           conflict == guarded /\ live = "B"
       IN /\ live' = IF conflict THEN live ELSE "none"
          /\ removed' = IF conflict \/ live = "none" THEN removed ELSE live
          /\ nextClaim' = (mode = "istio" /\ (~conflict \/ ~FailClosed))
    /\ UNCHANGED <<mode,lost>>
Next == Replace \/ Transient \/ LostReply \/ Delete \/ (phase = "done" /\ UNCHANGED vars)
KeepReplacement == removed # "B"
RetireClaim == phase = "done" => live # "A"
NoAmbiguousClaim == nextClaim => live = "none"
SuccessfulRetry == Retry /\ phase = "done" /\ lost /\ mode = "istio" /\ live = "none" => nextClaim
========================================================================
