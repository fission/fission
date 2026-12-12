------------------------ MODULE pooldeployment ------------------------
EXTENDS Naturals

(* A pool holds the UID of Deployment A. A status update may already
   have advanced its resource version before reconciliation starts.
   Another writer can then change the object or replace it under the
   same name. Startup adoption and a normal update both read before
   writing. Deletion needs only the original UID. Each API request is
   atomic. A rejected request leaves the local environment unchanged. *)
CONSTANTS FreshRead, MatchUID, UseVersion, DeleteUID, PublishOnError
VARIABLES phase, uid, rev, seen, changed, effect, published
vars == <<phase, uid, rev, seen, changed, effect, published>>
Init ==
    /\ phase = "start" /\ uid = "A" /\ rev \in 1..2
    /\ seen = 0 /\ changed = FALSE /\ effect = "none" /\ published = FALSE
Read ==
    /\ phase = "start"
    /\ phase' = IF MatchUID /\ uid # "A" THEN "done" ELSE "write"
    /\ seen' = IF FreshRead THEN rev ELSE 1
    /\ UNCHANGED <<uid, rev, changed, effect, published>>
Change(replace) ==
    /\ phase # "done" /\ ~changed
    /\ changed' = TRUE /\ rev' = rev + 1
    /\ uid' = IF replace THEN "B" ELSE uid
    /\ UNCHANGED <<phase, seen, effect, published>>
Write ==
    /\ phase = "write" /\ phase' = "done"
    /\ published' = (~UseVersion \/ rev = seen)
    /\ effect' = CASE ~published' -> "conflict"
                      [] uid # "A" -> "wrong"
                      [] rev # seen -> "lost"
                      [] OTHER -> "update"
    /\ UNCHANGED <<uid, rev, seen, changed>>
Reject ==
    /\ phase = "write" /\ phase' = "done"
    /\ effect' = "rejected" /\ published' = PublishOnError
    /\ UNCHANGED <<uid, rev, seen, changed>>
Delete ==
    /\ phase = "start" /\ phase' = "done"
    /\ effect' = IF uid = "A" THEN "delete" ELSE IF DeleteUID THEN "conflict" ELSE "wrong"
    /\ UNCHANGED <<uid, rev, seen, changed, published>>
Next == Read \/ Change(TRUE) \/ Change(FALSE) \/ Write \/ Reject \/ Delete \/ UNCHANGED vars
P1KeepReplacement == effect # "wrong"
P2NoLostWrite == effect # "lost"
P3CurrentRead == phase = "write" /\ ~changed => seen = rev
P4PublishOnSuccess == published = (effect = "update")
=========================================================================
