--------------------------- MODULE archiveprune ---------------------------
(* One candidate. Reference changes and shutdown may occur during the
   storage scan. The final Package read is the decision boundary. *)
CONSTANTS ReadAfterScan, CheckCancel, SerialDelete, RespectAge
VARIABLES phase, referenced, recent, cancelled, seen, deleted, panic
vars == <<phase, referenced, recent, cancelled, seen, deleted, panic>>
Init ==
    /\ phase = "scan" /\ referenced = FALSE /\ recent \in BOOLEAN
    /\ cancelled = FALSE /\ seen = FALSE /\ deleted = FALSE /\ panic = FALSE
Reference ==
    /\ phase = "scan" /\ ~referenced /\ referenced' = TRUE
    /\ UNCHANGED <<phase, recent, cancelled, seen, deleted, panic>>
Cancel ==
    /\ phase # "done" /\ ~cancelled /\ cancelled' = TRUE
    /\ UNCHANGED <<phase, referenced, recent, seen, deleted, panic>>
Inspect ==
    /\ phase = "scan" /\ phase' = "decide"
    /\ seen' = (ReadAfterScan /\ referenced)
    /\ UNCHANGED <<referenced, recent, cancelled, deleted, panic>>
Finish ==
    /\ phase = "decide" /\ phase' = "done"
    /\ LET candidate == ~seen /\ ~(RespectAge /\ recent)
       IN /\ panic' = (candidate /\ ~SerialDelete /\ cancelled)
          /\ deleted' = (candidate /\ ~(CheckCancel /\ cancelled))
    /\ UNCHANGED <<referenced, recent, cancelled, seen>>
Next == Reference \/ Cancel \/ Inspect \/ Finish
NoPanic == ~panic
KeepReferenced == referenced => ~deleted
KeepRecent == recent => ~deleted
Stop == cancelled => ~deleted
RemoveOrphan == phase = "done" /\ ~cancelled /\ ~referenced /\ ~recent => deleted
=============================================================================
