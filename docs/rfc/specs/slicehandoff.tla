-------------------------- MODULE slicehandoff --------------------------
(* Two namespace handlers share one function key. The old slice is the
   last one in the index. ApplySlice can find that entry before DeleteSlice
   unlinks it and then publish to an unreachable entry. Model two possible
   entry identities. Deletion can only unlink the original one.
   Pin models acquiring the entry lock before releasing the shard lock.
   While pinned, deletion cannot mutate or unlink the chosen entry. *)
CONSTANT Pin
VARIABLES linked, target, incoming, removal
vars == <<linked, target, incoming, removal>>

Init ==
    /\ linked = "original" /\ target = "none"
    /\ incoming = "start" /\ removal = "start"

Lookup ==
    /\ incoming = "start"
    /\ target' = IF linked = "none" THEN "new" ELSE linked
    /\ linked' = target'
    /\ incoming' = IF Pin THEN "locked" ELSE "selected"
    /\ UNCHANGED removal

LockEntry ==
    /\ incoming = "selected" /\ incoming' = "locked"
    /\ UNCHANGED <<linked, target, removal>>

Publish ==
    /\ incoming = "locked" /\ incoming' = "done"
    /\ UNCHANGED <<linked, target, removal>>

RemoveOld ==
    /\ removal = "start" /\ incoming # "locked"
    /\ removal' = IF incoming = "done" THEN "done" ELSE "empty"
    /\ UNCHANGED <<linked, target, incoming>>

Recheck ==
    /\ removal = "empty" /\ incoming # "locked"
    /\ linked' = IF incoming = "done" THEN linked ELSE "none"
    /\ removal' = "done"
    /\ UNCHANGED <<target, incoming>>

Done == incoming = "done" /\ removal = "done"
Next == Lookup \/ LockEntry \/ Publish \/ RemoveOld \/ Recheck
        \/ (Done /\ UNCHANGED vars)
H1PublishedSliceReachable == incoming = "done" => linked = target
=========================================================================
