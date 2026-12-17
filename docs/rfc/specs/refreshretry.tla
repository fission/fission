--------------------------- MODULE refreshretry ---------------------------
EXTENDS Naturals
CONSTANTS RetryFailure, RememberSuccess, CheckRevision
VARIABLES revision, queued, completed, applied, rolls, failed
vars == <<revision, queued, completed, applied, rolls, failed>>
Targets == {"live", "snapshot"}
Init ==
    /\ revision = 1 /\ queued = TRUE /\ completed = {}
    /\ applied = [t \in Targets |-> 0]
    /\ rolls = [t \in Targets |-> 0]
    /\ failed = FALSE
(* The next update can arrive while a failed attempt waits for backoff. *)
Rotate ==
    /\ revision = 1 /\ revision' = 2 /\ queued' = TRUE
    /\ completed' = IF CheckRevision THEN {} ELSE completed
    /\ rolls' = [t \in Targets |-> 0]
    /\ UNCHANGED <<applied, failed>>
Attempt ==
    /\ queued
    /\ \E errors \in SUBSET (Targets \ completed):
        /\ failed => errors = {}
        /\ LET success == Targets \ (completed \cup errors) IN
           /\ applied' = [t \in Targets |-> IF t \in success THEN revision ELSE applied[t]]
           /\ rolls' = [t \in Targets |-> IF t \in success THEN rolls[t]+1 ELSE rolls[t]]
           /\ completed' = IF RememberSuccess /\ errors # {} THEN completed \cup success ELSE {}
        /\ queued' = (RetryFailure /\ errors # {})
        /\ failed' = (errors # {})
        /\ UNCHANGED revision
Next == Rotate \/ Attempt
Fresh == ~queued => \A t \in Targets: applied[t] = revision
Once == \A t \in Targets: rolls[t] <= 1
=============================================================================
