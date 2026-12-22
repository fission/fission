------------------------ MODULE webhookcert ------------------------
(* Two replicas initially serve certificate A. A Helm render selects
   the next Secret and trust bundle. The API server and each replica
   can observe their updates independently. A required rotation may
   interrupt admission, but all consumers must agree after convergence. *)
CONSTANTS Reuse, CheckLifetime, CheckNames, CheckRotation, SharePair
VARIABLES reason, secret, bundle, pending
vars == <<reason,secret,bundle,pending>>
Consumers == {"api","pod1","pod2"}
Init ==
    /\ reason \in {"eligible","nearExpiry","namesChanged","forced","incomplete"}
    /\ secret = "unset" /\ bundle = "unset" /\ pending = Consumers
Render ==
    /\ secret = "unset"
    /\ LET keep == Reuse /\ reason # "incomplete"
                   /\ (CheckLifetime => reason # "nearExpiry")
                   /\ (CheckNames => reason # "namesChanged")
                   /\ (CheckRotation => reason # "forced")
       IN /\ secret' = IF keep THEN "A" ELSE "B"
          /\ bundle' = IF keep THEN "A" ELSE IF SharePair THEN "B" ELSE "C"
    /\ UNCHANGED <<reason,pending>>
Observe(w) ==
    /\ secret # "unset" /\ w \in pending
    /\ pending' = pending \ {w}
    /\ UNCHANGED <<reason,secret,bundle>>
Next == Render \/ (\E w \in Consumers : Observe(w)) \/ (pending = {} /\ UNCHANGED vars)
Current(w) == IF w \in pending THEN "A" ELSE IF w = "api" THEN bundle ELSE secret
Admission == \A w \in Consumers : Current(w) = Current("api")
StableAdmission == reason = "eligible" => Admission
ValidReuse == secret = "A" => reason \notin {"nearExpiry","incomplete"}
CorrectHost == secret = "A" => reason # "namesChanged"
RotationHonored == reason = "forced" => secret # "A"
EventualMatch == pending = {} => Admission
====================================================================
