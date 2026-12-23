------------------------- MODULE mqconsumer -------------------------
\* One name, two possible UIDs and two generations. A retry reads the
\* latest cache value, even if a newer event overtook the original retry.
CONSTANT Fault
VARIABLES desired, bound, live, queued, interrupted
vars == <<desired, bound, live, queued, interrupted>>
Init ==
    /\ desired = <<1,1>> /\ bound = desired
    /\ live = TRUE /\ queued = FALSE /\ interrupted = FALSE

Update(next) ==
    /\ desired = <<1,1>>
    /\ desired' = next
    /\ queued' = (queued \/ next[2] # desired[2] \/ Fault # "filter")
    /\ UNCHANGED <<bound, live, interrupted>>

Retry ==
    /\ ~queued /\ queued' = TRUE
    /\ UNCHANGED <<desired, bound, live, interrupted>>

\* The consumer can finish before a queued reconcile runs.
Finish ==
    /\ live /\ queued /\ live' = FALSE
    /\ UNCHANGED <<desired, bound, queued, interrupted>>

Reconcile ==
    /\ queued /\ queued' = FALSE
    /\ LET reuse == Fault # "restart" /\ (live \/ Fault = "dead")
                    /\ (bound[1] = desired[1] \/ Fault = "uid")
                    /\ bound[2] = desired[2]
       IN /\ bound' = IF reuse THEN bound ELSE desired
          /\ live' = (live \/ ~reuse)
          /\ interrupted' = (live /\ bound = desired /\ ~reuse)
    /\ UNCHANGED desired

Next == Update(<<1,2>>) \/ Update(<<2,1>>) \/ Retry \/ Finish \/ Reconcile
Current == ~queued => bound = desired
Running == ~queued => live
Stable == ~interrupted
=====================================================================
