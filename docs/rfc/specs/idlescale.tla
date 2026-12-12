--------------------------- MODULE idlescale ---------------------------
EXTENDS Naturals

(* One idle cache snapshot of deployment A. The Deployment GET can
   return A or a new deployment B with the same name. At most one
   competing update and one replacement can happen. Revision represents
   resourceVersion equality only. A successful UpdateScale is the final
   step. A cache touch after the last local check cannot be excluded by
   Kubernetes optimistic concurrency and is deliberately out of scope. *)
CONSTANTS Recheck, MatchUID, UseRevision
VARIABLES phase, deployment, updated, fresh, seen, expected
vars == <<phase, deployment, updated, fresh, seen, expected>>
Revision == <<deployment, updated>>
Pending == phase \in {"listed", "read", "sent"}

Init ==
    /\ phase = "listed" /\ deployment = "A" /\ updated = FALSE
    /\ fresh = FALSE /\ seen = "none" /\ expected = <<>>

Read ==
    /\ phase = "listed" /\ phase' = "read"
    /\ seen' = deployment /\ expected' = Revision
    /\ UNCHANGED <<fresh, deployment, updated>>

Replace ==
    /\ Pending /\ deployment = "A" /\ deployment' = "B"
    /\ UNCHANGED <<phase, updated, fresh, seen, expected>>

OtherWriter ==
    /\ Pending /\ ~updated /\ updated' = TRUE
    /\ UNCHANGED <<phase, deployment, fresh, seen, expected>>

Touch ==
    /\ phase \in {"listed", "read"} /\ ~fresh /\ fresh' = TRUE
    /\ UNCHANGED <<phase, deployment, updated, seen, expected>>

Decide ==
    /\ phase = "read"
    /\ phase' = IF (Recheck /\ fresh) \/ (MatchUID /\ seen # "A")
                THEN "skip" ELSE "sent"
    /\ UNCHANGED <<deployment, updated, fresh, seen, expected>>

UpdateScale ==
    /\ phase = "sent"
    /\ phase' = IF UseRevision /\ expected # Revision THEN "conflict" ELSE "scaled"
    /\ UNCHANGED <<deployment, updated, fresh, seen, expected>>

Next == Read \/ Replace \/ OtherWriter \/ Touch \/ Decide \/ UpdateScale
        \/ (~Pending /\ UNCHANGED vars)

S1StillIdle == phase = "scaled" => ~fresh
S2SameDeployment == phase = "scaled" => deployment = "A"
S3NoLostUpdate == phase = "scaled" => expected = Revision
=============================================================================
