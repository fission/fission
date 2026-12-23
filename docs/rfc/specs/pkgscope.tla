-------------------------- MODULE pkgscope --------------------------
(* Two namespaces contain packages of the same name. A function can
   change its reference after the controller lists it. *)
CONSTANTS DefaultRead, DefaultWatch, KeepExplicit, Recheck
VARIABLES owner, original, live, phase, lookup, queued, stamped
vars == <<owner, original, live, phase, lookup, queued, stamped>>
Namespaces == {"team", "default"}
Local(ns) == ns = "" \/ ns = owner
Resolve(ns, enabled) ==
    IF (ns = "" /\ enabled) \/ (ns # "" /\ ~KeepExplicit)
    THEN owner ELSE ns
Init == /\ owner \in Namespaces
        /\ original \in Namespaces \cup {""}
        /\ live = original
        /\ phase = "start"
        /\ lookup = ""
        /\ queued = FALSE
        /\ stamped = FALSE
Observe == /\ phase = "start"
           /\ lookup' = Resolve(original, DefaultRead)
           /\ queued' = (Resolve(original, DefaultWatch) = owner)
           /\ phase' = "listed"
           /\ UNCHANGED <<owner, original, live, stamped>>
Repoint == /\ phase = "listed"
           /\ live' \in Namespaces \ {owner}
           /\ phase' = "edited"
           /\ UNCHANGED <<owner, original, lookup, queued, stamped>>
Write == /\ phase \in {"listed", "edited"}
         /\ stamped' = (queued /\ (~Recheck \/ Resolve(live, DefaultWatch) = owner))
         /\ phase' = "done"
         /\ UNCHANGED <<owner, original, live, lookup, queued>>
Next == Observe \/ Repoint \/ Write
Routed == phase # "start" /\ Local(original) => lookup = owner
Watched == phase # "start" /\ Local(original) => queued
Distinct == phase # "start" /\ ~Local(original) => ~queued /\ lookup = original
Current == stamped => Local(live)
====================================================================
