---------------------------- MODULE routeowner ----------------------------
(* A and B share namespace, name and generation. A version and an alias
   still point to A. Observe either the delete or a coalesced replacement.
   Each event or resync reads a settled snapshot of the informer cache. *)
CONSTANTS PublicUID, InternalUID, CheckVersion, Cascade, PreserveFresh
VARIABLES live, public, internal, pin, suffix, fresh, phase, created
vars == <<live,public,internal,pin,suffix,fresh,phase,created>>
Init ==
    /\ live = "A" /\ public = "A" /\ internal = "A"
    /\ pin = "A" /\ suffix = "A" /\ fresh = "none" /\ phase = "initial" /\ created = FALSE
Change ==
    /\ phase = "initial" /\ live' \in {"none","B"}
    /\ phase' \in {"event","resync"}
    /\ fresh' = "none"
    /\ UNCHANGED <<public,internal,pin,suffix,created>>
NewSuffix ==
    /\ live = "B" /\ phase = "event" /\ fresh = "none"
    /\ fresh' = "B" /\ created' = TRUE
    /\ UNCHANGED <<public,internal,pin,suffix,live,phase>>
Resolved == IF live = "none" \/ (CheckVersion /\ live # "A") THEN "none" ELSE live
Apply ==
    /\ phase \in {"event","resync"}
    /\ public' = IF PublicUID \/ live = "none" THEN live ELSE public
    /\ internal' = IF InternalUID \/ live = "none" THEN live ELSE internal
    /\ pin' = Resolved
    /\ suffix' = IF phase = "resync" THEN Resolved
                  ELSE IF Cascade THEN "none" ELSE suffix
    /\ phase' = "done" /\ UNCHANGED <<live,created>>
    /\ fresh' = IF PreserveFresh THEN fresh ELSE "none"
Next == Change \/ NewSuffix \/ Apply \/ (phase = "done" /\ UNCHANGED vars)
KeepFresh == phase = "done" /\ created => fresh = "B"
PublicCurrent == phase = "done" => public = live
InternalCurrent == phase = "done" => internal = live
DropPin == phase = "done" => pin = "none"
DropSuffix == phase = "done" => suffix = "none"
==========================================================================
