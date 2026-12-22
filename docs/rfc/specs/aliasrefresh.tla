--------------------------- MODULE aliasrefresh ---------------------------
(* A live Function edit changes the sticky key. Alias replacement can
   change the split at generation 1. Both versions stay pinned throughout. *)
CONSTANTS FanOut, StickyRevision, InternalUID, PublicUID
VARIABLES desired, public, internal, stage
vars == <<desired, public, internal, stage>>
Init ==
    /\ desired = <<0,0>> /\ public = desired /\ internal = desired
    /\ stage = "ready"
Edit ==
    /\ stage = "ready"
    /\ desired' \in {<<1,0>>,<<0,1>>,<<1,1>>}
    /\ stage' \in {"event","resync"}
    /\ UNCHANGED <<public,internal>>
Changed(h, sticky, uid) ==
    (sticky /\ h[1] # desired[1]) \/ (uid /\ h[2] # desired[2])
Apply ==
    /\ stage \in {"event","resync"}
    /\ public' = IF Changed(public,TRUE,PublicUID) THEN desired ELSE public
    /\ internal' = IF (stage = "resync" \/ FanOut \/ desired[2] # 0)
                      /\ Changed(internal,StickyRevision,InternalUID)
                   THEN desired ELSE internal
    /\ stage' = "settled" /\ UNCHANGED desired
Next == Edit \/ Apply \/ (stage = "settled" /\ UNCHANGED vars)
StickyCurrent == stage = "settled" => internal[1] = desired[1]
SplitCurrent == stage = "settled" => internal[2] = desired[2]
PublicCurrent == stage = "settled" => public = desired
============================================================================
