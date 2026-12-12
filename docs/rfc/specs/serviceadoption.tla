------------------------- MODULE serviceadoption -------------------------
(* One headless Service listed at restart. A replacement or an in-place
   update invalidates the listed revision. A failed owner read is unknown. *)
CONSTANTS VerifyOwner, SweepUnknown, GuardDelete, GuardStamp
VARIABLES phase, owner, revision, result
vars == <<phase, owner, revision, result>>
Init ==
    /\ phase = "listed" /\ revision = "listed"
    /\ owner \in {"live", "gone", "unknown"} /\ result = "old"

Read ==
    /\ phase = "listed"
    /\ phase' = IF owner = "live" \/ (owner = "gone" /\ ~VerifyOwner) THEN "stamp"
                ELSE IF owner = "gone" THEN "delete" ELSE "skip"
    /\ UNCHANGED <<owner,revision,result>>
Change ==
    /\ phase # "done" /\ revision = "listed"
    /\ revision' \in {"updated","recreated"}
    /\ UNCHANGED <<phase,owner,result>>
Apply ==
    /\ phase \in {"stamp","delete","skip"}
    /\ result' = CASE phase = "stamp" ->
                        IF GuardStamp /\ revision # "listed" THEN result ELSE "adopted"
                    [] phase = "delete" ->
                        IF GuardDelete /\ revision # "listed" THEN result ELSE "absent"
                    [] OTHER -> IF SweepUnknown THEN "absent" ELSE result
    /\ phase' = "done"
    /\ UNCHANGED <<revision,owner>>
Next == Read \/ Change \/ Apply \/ (phase = "done" /\ UNCHANGED vars)
RetireOrphan == phase = "done" /\ owner = "gone" /\ revision = "listed" => result = "absent"
KeepWarm == phase = "done" /\ owner = "live" /\ revision = "listed" => result = "adopted"
PreserveUnknown == owner = "unknown" => result = "old"
ProtectNewer == revision # "listed" => result = "old"
=============================================================================
