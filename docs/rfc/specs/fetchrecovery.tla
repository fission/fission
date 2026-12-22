------------------------ MODULE fetchrecovery ------------------------
(* One staging name. Files represent nonempty payloads, not an empty
   directory. A restart can interrupt cleanup after each file removal.
   A replacement before binding has a different marker identity. *)
CONSTANTS RequireLock, VerifyOwner, Recheck, MarkerLast, ExplicitUnlock
VARIABLES kind, marker, payloads, phase, damaged, locked
vars == <<kind, marker, payloads, phase, damaged, locked>>
Init ==
    /\ kind \in {"active", "stale", "foreign"}
    /\ locked = (kind = "active")
    /\ marker = (kind # "foreign")
    /\ payloads = {"archive", "tree"}
    /\ phase = "scan" /\ damaged = FALSE

OwnerExit ==
    /\ kind = "active" /\ phase = "scan"
    /\ kind' = "stale"
    /\ locked' \in IF ExplicitUnlock THEN {FALSE} ELSE BOOLEAN
    /\ UNCHANGED <<marker, payloads, phase, damaged>>

Scan ==
    /\ phase = "scan"
    /\ phase' = IF (VerifyOwner /\ ~marker) \/ (RequireLock /\ locked)
                THEN "finish" ELSE "claimed"
    /\ UNCHANGED <<kind, marker, payloads, damaged, locked>>

Replace ==
    /\ phase = "claimed" /\ kind = "stale"
    /\ kind' = "replacement" /\ marker' = FALSE
    /\ payloads' = {"archive", "tree"}
    /\ UNCHANGED <<phase, damaged, locked>>

Bind ==
    /\ phase = "claimed"
    /\ phase' = IF Recheck /\ kind = "replacement" THEN "finish" ELSE "remove"
    /\ UNCHANGED <<kind, marker, payloads, damaged, locked>>

Delete ==
    /\ phase = "remove" /\ payloads # {}
    /\ \E file \in payloads : payloads' = payloads \ {file}
    /\ damaged' = (damaged \/ kind # "stale")
    /\ UNCHANGED <<kind, marker, phase, locked>>

Retire ==
    /\ phase = "remove" /\ marker
    /\ (MarkerLast => payloads = {})
    /\ marker' = FALSE
    /\ UNCHANGED <<kind, phase, payloads, damaged, locked>>

Finish ==
    /\ phase = "remove" /\ payloads = {} /\ ~marker
    /\ phase' = "finish"
    /\ UNCHANGED <<kind, marker, payloads, damaged, locked>>

Restart ==
    /\ phase \in {"claimed", "remove"}
    /\ phase' = "scan"
    /\ UNCHANGED <<kind, marker, payloads, damaged, locked>>

Next == OwnerExit \/ Scan \/ Replace \/ Bind \/ Delete \/ Retire \/ Finish \/ Restart
Protected == ~damaged
Recoverable == kind = "stale" /\ payloads # {} => marker
Reclaimed == phase = "finish" /\ kind = "stale" => payloads = {}
Progress == phase = "finish" \/ ENABLED Next
======================================================================
