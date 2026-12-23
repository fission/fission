---------------------------- MODULE archiveput ----------------------------
(* Local archive publication with an optional previous object.
   A two-part write can fail during copy, close, or publication. *)
CONSTANTS Stage, HideStaging, CheckSize, CheckClose, CleanFailure, CheckCancel, CheckDigest
VARIABLES phase, old, fault, visible, temporary
vars == <<phase, old, fault, visible, temporary>>
Init ==
    /\ phase = "start" /\ old \in {"absent","previous"}
    /\ fault \in {"none","size","copy","close","rename","cancel","digest"}
    /\ visible = old /\ temporary = FALSE
Write ==
    /\ phase = "start" /\ phase' = "writing"
    /\ visible' = IF Stage THEN old ELSE "partial"
    /\ temporary' = Stage
    /\ UNCHANGED <<old, fault>>
Finish ==
    /\ phase = "writing"
    /\ LET reject == fault = "copy" \/ (fault = "size" /\ CheckSize)
                         \/ (fault = "close" /\ CheckClose)
                         \/ (fault = "cancel" /\ CheckCancel)
                         \/ (fault = "digest" /\ CheckDigest)
       IN phase' = IF reject THEN "abort" ELSE "closed"
    /\ UNCHANGED <<old, fault, visible, temporary>>
Publish ==
    /\ phase = "closed"
    /\ phase' = IF fault = "rename" THEN "abort" ELSE "published"
    /\ visible' = IF fault = "rename" THEN visible ELSE "new"
    /\ temporary' = (fault = "rename" /\ temporary)
    /\ UNCHANGED <<old, fault>>
Abort ==
    /\ phase = "abort" /\ phase' = "failed"
    /\ temporary' = (temporary /\ ~CleanFailure)
    /\ UNCHANGED <<old, fault, visible>>
Next == Write \/ Finish \/ Publish \/ Abort
Atomic == phase # "published" => visible = old
Private == temporary => HideStaging
Complete == phase = "published" => fault = "none" /\ visible = "new"
Clean == phase = "failed" => ~temporary
=============================================================================
