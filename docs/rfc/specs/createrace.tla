------------------------ MODULE createrace ------------------------
(* A single reconciliation either finds an existing object, creates one
   itself or loses a create race. A winner can vanish before the next GET.
   A Service adoption write can also fail after a successful read.
   Deployment timeouts go through the executor's cleanup decision. *)
CONSTANTS TrackCreator, RecheckWinner, RejectDeleting, ProtectMissing, FixTarget
VARIABLES kind, origin, state, phase, created, limits, target
vars == <<kind, origin, state, phase, created, limits, target>>
Init ==
    /\ kind \in {"deployment","hpa","service"}
    /\ origin \in {"found","created","raced"}
    /\ state \in CASE origin = "created" -> {"live"}
                   [] origin = "found" -> {"live","deleting"}
                   [] kind = "service" -> {"live","deleting","gone","unknown","updateFailed"}
                   [] OTHER -> {"live","deleting","gone","unknown"}
    /\ phase = "get" /\ created = FALSE
    /\ limits = (origin = "created") /\ target = (origin = "created")
Lookup ==
    /\ phase = "get"
    /\ created' = (origin = "created" \/ (~TrackCreator /\ origin = "raced"))
    /\ phase' = CASE state \in {"gone","unknown"} -> IF ProtectMissing THEN "retry" ELSE "cleanup"
                  [] state = "deleting" /\ RejectDeleting -> "retry"
                  [] OTHER -> "reconcile"
    /\ UNCHANGED <<kind, origin, state, limits, target>>
Reconcile ==
    /\ phase = "reconcile"
    /\ LET apply == origin # "raced" \/ RecheckWinner
       IN /\ limits' = (limits \/ apply)
          /\ target' = (target \/ (apply /\ FixTarget))
    /\ phase' = CASE state = "updateFailed" -> IF ProtectMissing THEN "retry" ELSE "cleanup"
                  [] kind = "deployment" -> "wait"
                  [] OTHER -> "return"
    /\ UNCHANGED <<kind, origin, state, created>>
Wait ==
    /\ phase = "wait"
    /\ phase' \in {"return", IF created THEN "cleanup" ELSE "retry"}
    /\ UNCHANGED <<kind, origin, state, created, limits, target>>
Next == Lookup \/ Reconcile \/ Wait
OwnedCleanup == phase = "cleanup" => origin = "created"
Live == phase \in {"wait","return"} => state = "live"
Bounds == phase = "return" /\ kind = "hpa" => limits
Target == phase = "return" /\ kind = "hpa" => target
CreateProgress == origin = "created" => phase # "retry"
==================================================================
