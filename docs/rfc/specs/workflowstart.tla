------------------------- MODULE workflowstart -------------------------
EXTENDS Naturals

(* Two controllers observed an empty stream. One can now resolve the
   Workflow. The other still holds a missing-reference error after the
   grace period. A third actor may delete the run at any point. After
   cleanup Trim preserves only the stream head. A stale reader can retry
   once after a conflict, unless the missing payload proves deletion. *)
CONSTANTS RequireEmpty, SealEmpty, CheckProgress
VARIABLES head, deleted, sealedAt, started, failed, worker, retries
vars == <<head, deleted, sealedAt, started, failed, worker, retries>>
Init ==
    /\ head = 0 /\ deleted = FALSE /\ sealedAt = 0 /\ started = FALSE /\ failed = FALSE
    /\ worker = "start" /\ retries = 0

Start ==
    /\ worker = "start"
    /\ worker' = IF head = 0 THEN "done" ELSE "refold"
    /\ started' = (head = 0)
    /\ head' = IF head = 0 THEN 1 ELSE head
    /\ UNCHANGED <<deleted, sealedAt, failed, retries>>

Refold ==
    /\ worker = "refold"
    /\ IF deleted /\ ~CheckProgress
       THEN /\ retries' = 1 /\ worker' = "start"
       ELSE /\ retries' = retries /\ worker' = "done"
    /\ UNCHANGED <<head, deleted, sealedAt, started, failed>>

Missing ==
    /\ ~failed /\ (~RequireEmpty \/ head = 0)
    /\ failed' = TRUE /\ head' = head + 1
    /\ UNCHANGED <<deleted, sealedAt, started, worker, retries>>

Cleanup ==
    /\ ~deleted /\ deleted' = TRUE
    /\ head' = IF SealEmpty /\ head = 0 THEN 1 ELSE head
    /\ sealedAt' = head'
    /\ UNCHANGED <<started, failed, worker, retries>>

Next == Start \/ Refold \/ Missing \/ Cleanup \/ UNCHANGED vars
W15OneDecision == ~(started /\ failed)
W16NoRestart == deleted => head = sealedAt
W17NoSpin == retries = 0
=========================================================================
