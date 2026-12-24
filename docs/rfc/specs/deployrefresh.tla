------------------------- MODULE deployrefresh -------------------------
(* One file projection changes. The workload namespace may differ from
   the Function namespace and the runtime can have a custom name. *)
CONSTANTS UseOwnerNS, UseMain, KeepImage, CheckIdentity, CheckRevision
VARIABLES split, custom, phase, owner, revision, main, extra, image
vars == <<split, custom, phase, owner, revision, main, extra, image>>
Init ==
    /\ split \in BOOLEAN /\ custom \in BOOLEAN
    /\ phase = "listed" /\ owner = "original" /\ revision = "listed"
    /\ main = "old" /\ extra = FALSE /\ image = "selected"

Race ==
    /\ phase = "listed" /\ phase' = "write"
    /\ \/ UNCHANGED <<owner, revision>>
       \/ /\ owner' = "replacement" /\ revision' = "new"
       \/ /\ owner' = owner /\ revision' = "edited"
    /\ UNCHANGED <<split, custom, main, extra, image>>

Write ==
    /\ phase = "write" /\ phase' = "done"
    /\ LET same == ~CheckIdentity \/ owner = "original"
           fresh == ~CheckRevision \/ revision # "edited"
           target == ~custom \/ UseMain
       IN IF same /\ fresh
          THEN /\ main' = IF ~target THEN main ELSE IF split /\ ~UseOwnerNS THEN "wrong" ELSE "current"
               /\ extra' = ~target
               /\ image' = IF KeepImage THEN image ELSE "default"
          ELSE UNCHANGED <<main, extra, image>>
    /\ UNCHANGED <<split, custom, owner, revision>>
Next == Race \/ Write
Scoped == owner # "original" => main = "old"
ConcurrentEdit == revision = "edited" => main = "old"
Topology == ~extra
Runtime == image = "selected"
Updated == phase = "done" /\ revision = "listed" /\ ~extra => main = "current"
=========================================================================
