------------------------ MODULE objectteardown ------------------------
(* One object kind at a name shared with another kind. The other kind
   matched the selector. A failed list can fall back to a cached name.
   If metadata can override identity labels, a foreign object can match.
   UID and resourceVersion comparisons abstract the API delete preconditions. *)
CONSTANTS CheckKind, CheckFallback, CheckUID, CheckVersion, ProtectLabels
VARIABLES matched, source, phase, change
vars == <<matched,source,phase,change>>
Init ==
    /\ matched \in BOOLEAN
    /\ source \in {"list","fallback"}
    /\ phase = "inspect"
    /\ change = "none"
Inspect ==
    /\ phase = "inspect"
    /\ LET check == IF source = "list" THEN CheckKind ELSE CheckFallback
       IN phase' = IF matched \/ ~check \/ ~ProtectLabels THEN "selected" ELSE "skip"
    /\ UNCHANGED <<matched,source,change>>
ConcurrentWrite ==
    /\ phase = "selected"
    /\ change' \in {"none","replace","relabel","gone"}
    /\ phase' = "delete"
    /\ UNCHANGED <<matched,source>>
Delete ==
    /\ phase = "delete"
    /\ phase' = CASE change = "gone" -> "absent"
                  [] change = "replace" /\ CheckUID -> "conflict"
                  [] change = "relabel" /\ CheckVersion -> "conflict"
                  [] OTHER -> "deleted"
    /\ UNCHANGED <<matched,source,change>>
Next == Inspect \/ ConcurrentWrite \/ Delete
SelectedKind == phase = "selected" => matched
SameObject == phase = "deleted" => change # "replace"
SameOwner == phase = "deleted" => change # "relabel"
StableRemoval == matched /\ change = "none" => phase \notin {"skip","absent","conflict"}
======================================================================
