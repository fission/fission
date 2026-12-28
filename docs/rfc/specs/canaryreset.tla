-------------------------- MODULE canaryreset --------------------------
(* A completed rollout receives a spec change. Its generation event
   must not enqueue a second step before the CLI writes pending.
   A competing write before a status retry is represented by Interfere.
   The controller's own first pending write must respect the step timer. *)
CONSTANTS SkipTerminal, WakeReset, IgnoreProgress, CheckUID, CheckGeneration, CheckStatus
VARIABLES state, queued, cli, shifted, overwritten, worker
vars == <<state, queued, cli, shifted, overwritten, worker>>

Init ==
    /\ state \in {"terminal", "empty"}
    /\ queued = (state = "empty" \/ ~SkipTerminal)
    /\ cli = IF state = "terminal" THEN "reset" ELSE "done"
    /\ worker = FALSE
    /\ shifted = FALSE /\ overwritten = FALSE

(* A worker may take the first event but read the cache only after
   the reset, while a second event queues another step. *)
Take ==
    /\ queued /\ ~worker
    /\ worker' = TRUE /\ queued' = FALSE
    /\ UNCHANGED <<state, cli, shifted, overwritten>>

ObserveTerminal ==
    /\ worker /\ state = "terminal"
    /\ worker' = FALSE
    /\ UNCHANGED <<state, queued, cli, shifted, overwritten>>

Interfere ==
    /\ cli = "reset" /\ state = "terminal"
    /\ state' \in {"replacement", "edited", "aborted", "completed"}
    /\ UNCHANGED <<queued, cli, shifted, overwritten, worker>>

Allowed ==
    /\ CheckUID => state # "replacement"
    /\ CheckGeneration => state # "edited"
    /\ CheckStatus => state \notin {"aborted", "completed"}

Reset ==
    /\ cli = "reset" /\ cli' = "done"
    /\ state' = IF Allowed THEN "pending" ELSE state
    /\ queued' = (queued \/ (Allowed /\ WakeReset))
    /\ overwritten' = (Allowed /\ state # "terminal")
    /\ UNCHANGED <<shifted, worker>>

Step ==
    /\ worker /\ state \in {"pending", "empty"} /\ ~shifted
    /\ state' = "pending" /\ shifted' = TRUE
    /\ queued' = (queued \/ ~IgnoreProgress) /\ worker' = FALSE
    /\ UNCHANGED <<cli, overwritten>>

Next == Take \/ ObserveTerminal \/ Interfere \/ Reset \/ Step
Scheduled == state = "pending" /\ ~shifted => (queued \/ worker)
RespectTimer == shifted => ~queued
KeepNewer == ~overwritten
=========================================================================
