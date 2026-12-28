------------------------- MODULE functionedit -------------------------
EXTENDS Naturals
(* One timeout edit with an optional Package write. A competing writer
   may change any combination of scale, stamp, binding and identity
   between the first read and PUT. Versions are opaque. *)
CONSTANTS Fresh, SameUID, Bound, KeepStamp, PrepareOnce
VARIABLES phase, live, editPkg, writes, changes
Original == [uid |-> "A", pkg |-> "p", stamp |-> "old", scale |-> 5, timeout |-> 10]
Init ==
    /\ phase = "prepared" /\ live = Original /\ changes = {}
    /\ editPkg \in BOOLEAN
    /\ writes = IF editPkg THEN 1 ELSE 0

Conflict ==
    /\ phase = "prepared"
    /\ changes' \in SUBSET {"replace", "rebind", "scale", "builder"}
    /\ live' = [live EXCEPT
          !.uid = IF "replace" \in changes' THEN "B" ELSE @,
          !.pkg = IF "rebind" \in changes' THEN "q" ELSE @,
          !.scale = IF "scale" \in changes' THEN 9 ELSE @,
          !.stamp = IF "builder" \in changes' THEN "built" ELSE @]
    /\ phase' = "retry"
    /\ UNCHANGED <<writes, editPkg>>

Reject == (SameUID /\ live.uid # Original.uid)
          \/ (editPkg /\ Bound /\ live.pkg # Original.pkg)
Apply ==
    /\ phase \in {"prepared", "retry"}
    /\ phase' = IF Reject THEN "stop" ELSE "saved"
    /\ live' = IF Reject THEN live ELSE
          [live EXCEPT !.timeout = 33,
                       !.scale = IF Fresh THEN @ ELSE Original.scale,
                       !.stamp = IF editPkg /\ (~KeepStamp \/ @ = Original.stamp)
                                 THEN "prepared" ELSE @]
    /\ writes' = IF phase = "retry" /\ editPkg /\ ~PrepareOnce
                 THEN writes + 1 ELSE writes
    /\ UNCHANGED <<changes, editPkg>>

Next == Conflict \/ Apply
PreserveScale == "scale" \in changes => live.scale = 9
PreserveBuilder == "builder" \in changes => live.stamp = "built"
ProtectReplacement == live.uid # Original.uid => live.timeout = 10
ProtectBinding == editPkg /\ live.pkg # Original.pkg => live.timeout = 10
OneWrite == writes <= 1
Applied == phase \in {"saved", "stop"} /\ live.uid = Original.uid
           /\ (~editPkg \/ live.pkg = Original.pkg)
           => live.timeout = 33 /\ (editPkg /\ "builder" \notin changes => live.stamp = "prepared")
========================================================================
