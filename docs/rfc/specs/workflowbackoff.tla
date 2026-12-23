------------------------- MODULE workflowbackoff -------------------------
EXTENDS Naturals

(* A task fails. With a retry remaining the fold stays on the task.
   Otherwise Catch runs a recovery step and loops back to that task.
   Both paths now see the same recorded failure in the state history.
   The first must wait for its retry timer. The second must schedule
   immediately, even if the old error was retryable. A fresh decision
   after replay is computed from the same durable state each time. *)
CONSTANT Mode
VARIABLES attempt, error, phase, timer, action
vars == <<attempt, error, phase, timer, action>>
Init ==
    /\ attempt \in {1, 2} /\ error \in {"permanent", "transient"}
    /\ phase = "failed" /\ timer = FALSE /\ action = "none"

Fold ==
    /\ phase = "failed"
    /\ phase' = IF error = "transient" /\ attempt = 1 THEN "retry" ELSE "catch"
    /\ UNCHANGED <<attempt, error, timer, action>>

Return ==
    /\ phase = "catch" /\ phase' = "revisit"
    /\ UNCHANGED <<attempt, error, timer, action>>

Decide ==
    /\ phase \in {"retry", "revisit"} /\ action = "none"
    /\ LET eligible == CASE Mode = "always" -> TRUE
                           [] Mode = "unbounded" -> error = "transient"
                           [] Mode = "never" -> FALSE
                           [] OTHER -> error = "transient" /\ attempt < 2
       IN action' = IF eligible /\ ~timer THEN "arm" ELSE "schedule"
    /\ UNCHANGED <<attempt, error, phase, timer>>

Fire ==
    /\ action = "arm" /\ timer' = TRUE /\ action' = "none"
    /\ UNCHANGED <<attempt, error, phase>>

Next == Fold \/ Return \/ Decide \/ Fire \/ UNCHANGED vars
W25NoBackoffAfterCatch == phase = "revisit" => action # "arm"
W26RetryWaits == (phase = "retry" /\ action = "schedule") => timer
=========================================================================
