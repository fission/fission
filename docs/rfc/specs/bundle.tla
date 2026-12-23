----------------------------- MODULE bundle -----------------------------
(* A service can return after starting a worker. A job finishes immediately.
   The worker cooperates with cancellation. Model one failure or signal,
   including a startup error after partial initialization. *)
CONSTANTS FailFast, Propagate, CancelFirst, WaitJob, ReportWorker
VARIABLES phase, worker, cause, cancelled
vars == <<phase, worker, cause, cancelled>>
Init ==
    /\ phase = "start" /\ worker = "running"
    /\ cause = "none" /\ cancelled = FALSE
Start ==
    /\ phase = "start"
    /\ cause' \in {"none", "startup", "job"}
    /\ phase' = CASE cause' = "none" -> "wait"
                    [] cause' = "startup" /\ ~FailFast -> "wait"
                    [] cause' = "job" /\ WaitJob -> "wait"
                    [] OTHER -> "drain"
    /\ cancelled' = (phase' = "drain" /\ CancelFirst)
    /\ UNCHANGED worker
WorkerError ==
    /\ phase = "wait" /\ cause = "none"
    /\ worker' = "stopped" /\ cause' = "failure"
    /\ cancelled' = Propagate
    /\ phase' = IF Propagate THEN "drain" ELSE "wait"
Signal ==
    /\ phase = "wait" /\ cause = "none"
    /\ cause' = "signal" /\ cancelled' = TRUE /\ phase' = "drain"
    /\ UNCHANGED worker
Stop ==
    /\ cancelled /\ worker = "running" /\ worker' = "stopped"
    /\ UNCHANGED <<phase,cause,cancelled>>
Exit ==
    /\ phase = "drain" /\ worker = "stopped"
    /\ phase' = IF cause = "startup" \/ (cause = "failure" /\ ReportWorker) THEN "error" ELSE "success"
    /\ UNCHANGED <<worker,cause,cancelled>>
Next == Start \/ WorkerError \/ Signal \/ Stop \/ Exit
        \/ (phase \in {"error","success"} /\ UNCHANGED vars)
OnlyHealthyWaits == phase = "wait" => cause = "none"
CanDrain == phase = "drain" => (cancelled \/ worker = "stopped")
ExitStatus == /\ (phase = "error" => cause \in {"startup","failure"})
              /\ (phase = "success" => cause \in {"signal","job"})
============================================================================
