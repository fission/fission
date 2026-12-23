-------------------------- MODULE routerdrain --------------------------
EXTENDS Naturals
\* Two HTTP handlers and one hijacked connection at cancellation. Each hands off a different executor
\* release before returning. Network calls may stall indefinitely.
CONSTANTS HoldUpgrade, CoverHTTP, JoinUnTap, JoinCleanup, SharedBudget
VARIABLES handlers, pending, tracked, elapsed, remaining, exited
vars == <<handlers,pending,tracked,elapsed,remaining,exited>>
Budget == 3
Manager == IF CoverHTTP THEN Budget + 1 ELSE 1
Init ==
    /\ handlers = {"untap","cleanup","socket"}
    /\ pending = {} /\ tracked = {}
    /\ elapsed = 0 /\ remaining = Budget /\ exited = FALSE
Return(h) ==
    /\ ~exited /\ h \in handlers /\ remaining > 0
    /\ handlers' = handlers \ {h}
    /\ pending' = pending \cup {h}
    /\ tracked' = IF (IF h = "cleanup" THEN JoinCleanup ELSE JoinUnTap)
                  THEN tracked \cup {h} ELSE tracked
    /\ remaining' = IF ~SharedBudget /\ handlers' = {} THEN Budget ELSE remaining
    /\ UNCHANGED <<elapsed,exited>>
Finish(h) ==
    /\ ~exited /\ h \in pending
    /\ pending' = pending \ {h} /\ tracked' = tracked \ {h}
    /\ UNCHANGED <<handlers,remaining,elapsed,exited>>
Tick ==
    /\ ~exited /\ remaining > 0 /\ elapsed < Manager
    /\ elapsed' = elapsed + 1 /\ remaining' = remaining - 1
    /\ UNCHANGED <<handlers,pending,tracked,exited>>
\* Shutdown has already forgotten the socket. The release group must
\* hold it until Return registers its UnTap in the same step.
Visible == IF HoldUpgrade THEN handlers ELSE handlers \ {"socket"}
Exit ==
    /\ ~exited
    /\ (elapsed >= Manager \/ remaining = 0 \/ (Visible = {} /\ tracked = {}))
    /\ exited' = TRUE
    /\ UNCHANGED <<handlers,pending,tracked,elapsed,remaining>>
Next == Tick \/ Exit \/ (\E h \in handlers : Return(h))
        \/ (\E h \in pending : Finish(h)) \/ (exited /\ UNCHANGED vars)
Spec == Init /\ [][Next]_vars /\ WF_vars(Tick) /\ WF_vars(Exit)
NoEarlyExit == (exited /\ elapsed < Budget) => (handlers = {} /\ pending = {})
OneBudget == elapsed <= Budget
Terminates == <>exited
=========================================================================
