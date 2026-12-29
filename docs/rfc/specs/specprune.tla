---------------------------- MODULE specprune ----------------------------
(* A single namespace/name in a cluster-wide list. Adoption concerns only
   declared objects. A competing write may occur before DELETE. *)
CONSTANTS OwnOnly, RequireOwner, MatchUID, MatchVersion, RecheckOwner, RespectPreview
VARIABLES phase, deployment, owner, desired, adopt, dry, event, preview, deleted, revision, candidate

Init ==
    /\ phase = "listed"
    /\ deployment \in {"A", ""}
    /\ owner \in {"A", "B", ""}
    /\ desired \in BOOLEAN /\ adopt \in BOOLEAN /\ dry \in BOOLEAN
    /\ revision = 1 /\ candidate = 1
    /\ event = "none" /\ preview = FALSE /\ deleted = FALSE

Owned == deployment # "" /\ deployment = owner
Plan ==
    /\ phase = "listed"
    /\ preview' = (~desired /\ ((owner = deployment /\ (deployment # "" \/ ~RequireOwner))
                                  \/ (adopt /\ ~OwnOnly)))
    /\ phase' = "planned"
    /\ UNCHANGED <<deployment, owner, desired, adopt, dry, event, deleted, revision, candidate>>

Race ==
    /\ phase = "planned" /\ event = "none"
    /\ event' \in {"status", "transfer", "replace"}
    /\ revision' = 2
    /\ UNCHANGED <<phase, deployment, owner, desired, adopt, dry, preview, deleted, candidate>>

Commit ==
    /\ phase = "planned"
    /\ LET attempt == preview /\ (~dry \/ ~RespectPreview)
           conflict == (MatchVersion /\ candidate # revision)
                       \/ (MatchUID /\ event = "replace")
       IN /\ deleted' = (attempt /\ ~conflict)
          /\ phase' = IF attempt /\ conflict THEN "refresh" ELSE "done"
    /\ UNCHANGED <<deployment, owner, desired, adopt, dry, preview, event, revision, candidate>>

Refresh ==
    /\ phase = "refresh"
    /\ phase' = IF (MatchUID /\ event = "replace") \/ (RecheckOwner /\ event = "transfer")
                THEN "done" ELSE "planned"
    /\ candidate' = revision
    /\ UNCHANGED <<deployment, owner, desired, adopt, dry, preview, event, revision, deleted>>

Next == Plan \/ Race \/ Commit \/ Refresh
ForeignSafe == deployment # "" /\ owner # deployment => ~preview
EmptySafe == deployment = "" => ~preview
KeepDesired == desired => ~preview
KeepReplacement == event = "replace" => ~deleted
KeepTransferred == event = "transfer" => ~deleted
PreviewOnly == dry => ~deleted
PruneOwned == phase = "done" /\ Owned /\ ~desired /\ ~dry /\
              event \in {"none","status"} => deleted
==========================================================================
