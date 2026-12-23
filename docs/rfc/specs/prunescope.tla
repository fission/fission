---------------------------- MODULE prunescope ----------------------------
(* One old archive. Static mode can only enumerate the initial namespace.
   Tenant-scoped archives have a known owner. Legacy IDs have none. *)
CONSTANTS WideRead, RequireSuccess, CheckOwner
VARIABLES mode, owner, ref, denied, phase, read, deleted
Initial == {"default"}
All == Initial \cup {"late"}
vars == <<mode, owner, ref, denied, phase, read, deleted>>
Init ==
    /\ mode \in {"static", "dynamic", "cluster"}
    /\ owner \in All \cup {"legacy"}
    /\ ref \in All \cup {"none"}
    /\ owner # "legacy" => ref \in {owner, "none"}
    /\ mode = "static" /\ owner = "legacy" => ref # "late"
    /\ denied \in BOOLEAN
    /\ phase = "start" /\ read = {} /\ deleted = FALSE
ListPackages ==
    /\ phase = "start" /\ phase' = "listed"
    /\ read' = IF denied THEN {} ELSE
                IF WideRead /\ mode # "static" THEN All ELSE Initial
    /\ UNCHANGED <<mode, owner, ref, denied, deleted>>
Decide ==
    /\ phase = "listed" /\ phase' = "done"
    /\ deleted' = (ref \notin read /\ (~RequireSuccess \/ ~denied)
                   /\ (~CheckOwner \/ owner = "legacy" \/ owner \in read))
    /\ UNCHANGED <<mode, owner, ref, denied, read>>
Next == ListPackages \/ Decide
CompleteRead == phase = "listed" /\ ~denied /\ mode # "static" => read = All
FailClosed == denied => ~deleted
KnownOwner == deleted /\ owner # "legacy" => owner \in read
Live == ref # "none" => ~deleted
Prune == phase = "done" /\ ~denied /\ ref = "none" /\
         (owner = "legacy" \/ owner \in read) => deleted
=============================================================================
