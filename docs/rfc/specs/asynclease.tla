-------------------------- MODULE asynclease --------------------------
EXTENDS Naturals
\* The store grants a lease at time zero. The reply may arrive after
\* expiry. A second worker can take an unsettled message at expiry.
CONSTANTS ChargeDelay, CheckStart, ReserveSettle
VARIABLES now, phase, deadline, second
vars == <<now, phase, deadline, second>>
TTL == 6
Settle == 2
Window == TTL - (IF ReserveSettle THEN Settle ELSE 1)
Init ==
    /\ now = 0 /\ phase = "waiting" /\ deadline = 0 /\ second = FALSE
Start ==
    /\ phase = "waiting"
    /\ deadline' = IF ChargeDelay THEN Window ELSE now + Window
    /\ phase' = IF CheckStart /\ now >= deadline' THEN "skip" ELSE "running"
    /\ UNCHANGED <<now,second>>
Tick ==
    /\ phase \in {"waiting","running"} /\ now < 2 * TTL
    /\ now' = now + 1
    /\ phase' = IF phase = "running" /\ now' >= deadline THEN "settling" ELSE phase
    /\ UNCHANGED <<deadline,second>>
Finish ==
    /\ phase = "running" /\ phase' = "settling"
    /\ UNCHANGED <<now,deadline,second>>
Reclaim ==
    /\ now >= TTL /\ ~second
    /\ second' = TRUE /\ UNCHANGED <<now,phase,deadline>>
Next == Start \/ Tick \/ Finish \/ Reclaim
        \/ (phase \in {"settling","skip"} /\ UNCHANGED vars)
NoOverlap == second => phase # "running"
HasBudget == phase = "running" => now < deadline
RoomToSettle == phase = "settling" => now + Settle <= TTL
=========================================================================
