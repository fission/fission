----------------------- MODULE scalelookup -----------------------
EXTENDS Naturals
(* Starts after the last idle check. Two old entries share one Service.
   One replacement can be published before the API response.
   Informer readiness stays true throughout to expose stale handouts. *)
CONSTANTS WaitForWrite, RecordSuccess, RecordUnknown, BoundByStart
VARIABLES write, owner, through, reader, served
vars == <<write,owner,through,reader,served>>

Init ==
    /\ write = "pending" /\ owner = 1 /\ through = 0
    /\ reader \in {"first","sibling"} /\ served = "none"

Publish ==
    /\ owner = 1 /\ owner' = 3
    /\ UNCHANGED <<write, through, reader, served>>

Complete ==
    /\ write = "pending" /\ write' \in {"success","conflict","lostBeforeCommit","lostAfterCommit"}
    /\ through' = IF CASE write' = "success" -> RecordSuccess
                       [] write' = "conflict" -> FALSE
                       [] OTHER -> RecordUnknown
                  THEN IF BoundByStart \/ owner = 1 THEN 2 ELSE 3
                  ELSE 0
    /\ UNCHANGED <<owner, reader, served>>

Lookup ==
    /\ served = "none"
    /\ ~WaitForWrite \/ write # "pending"
    /\ LET id == IF reader = "first" THEN owner ELSE 2
       IN served' = IF id = 3 /\ id <= through THEN "lostNew"
                    ELSE IF id <= through THEN "miss"
                    ELSE IF id = 3 THEN "new" ELSE "old"
    /\ UNCHANGED <<write, owner, through, reader>>

Next == Publish \/ Complete \/ Lookup
Wait == write = "pending" => served = "none"
NoOldHit == write \in {"success","lostAfterCommit"} => served # "old"
ConflictPreserves == write = "conflict" => served # "miss"
ReplacementSurvives == served # "lostNew"
==================================================================
