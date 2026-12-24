---------------------------- MODULE configadopt ----------------------------
(* A specialized pool pod loads one configuration key. Its generation may
   become a pinned snapshot while the live Function drops the reference.
   A replacement or update advances the revision. *)
EXTENDS Naturals
CONSTANTS CaptureBefore, CompareRevision, SelectSnapshot, RejectUnknown
VARIABLES phase, current, loaded, stamp, pinned, legacy, adopted
vars == <<phase, current, loaded, stamp, pinned, legacy, adopted>>
Init ==
    /\ phase = "load" /\ current = 1 /\ loaded = 0 /\ stamp = 0
    /\ pinned \in BOOLEAN /\ legacy \in BOOLEAN /\ adopted = FALSE
Load ==
    /\ phase = "load" /\ phase' = "publish"
    /\ loaded' = current
    /\ stamp' = IF CaptureBefore /\ ~legacy THEN current ELSE 0
    /\ UNCHANGED <<current, pinned, legacy, adopted>>
Publish ==
    /\ phase = "publish" /\ phase' = "offline"
    /\ stamp' = IF CaptureBefore \/ legacy THEN stamp ELSE current
    /\ UNCHANGED <<current, loaded, pinned, legacy, adopted>>
Rotate ==
    /\ phase \in {"publish", "offline"} /\ current < 3
    /\ current' = current + 1
    /\ UNCHANGED <<phase, loaded, stamp, pinned, legacy, adopted>>
Adopt ==
    /\ phase = "offline" /\ phase' = "done"
    /\ LET expected == IF pinned /\ ~SelectSnapshot THEN 0 ELSE current
       IN adopted' = IF stamp = 0 THEN ~RejectUnknown ELSE ~CompareRevision \/ stamp = expected
    /\ UNCHANGED <<current, loaded, stamp, pinned, legacy>>
Next == Load \/ Publish \/ Rotate \/ Adopt
Fresh == adopted => loaded = current
Verified == adopted => ~legacy
KeepWarm == phase = "done" /\ ~legacy /\ loaded = current => adopted
=============================================================================
