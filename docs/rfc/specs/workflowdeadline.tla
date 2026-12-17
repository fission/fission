------------------- MODULE workflowdeadline -------------------
EXTENDS Naturals
\* A quiet run is waiting longer than its deadline. Time is discrete.
\* A status write can consume the remaining budget. A positive minimum
\* delay represents an immediate check. Queue servicing is assumed prompt.
CONSTANT Fault
VARIABLES now, phase, wake
Deadline == 3
Resync == 60
Retry == 5
Init == /\ now = 0 /\ phase = "check" /\ wake = 0

Check ==
    /\ phase = "check"
    /\ LET expired == IF Fault = "strict" THEN now > Deadline ELSE now >= Deadline
       IN phase' = IF expired THEN "timeout" ELSE "status"
    /\ UNCHANGED <<now, wake>>

Status(failed, elapsed) ==
    /\ phase = "status"
    /\ now' = now + elapsed
    /\ LET interval == IF failed THEN Retry ELSE Resync
           skip == IF failed THEN Fault = "retry" ELSE Fault = "resync"
           left == IF now' < Deadline THEN Deadline - now'
                   ELSE IF Fault = "zero" THEN 0 ELSE 1
           delay == IF skip \/ interval < left THEN interval ELSE left
       IN /\ wake' = now' + delay
          /\ phase' = IF delay = 0 THEN "idle" ELSE "queued"

\* An event may requeue the run sooner. No event extends the deadline.
Wake ==
    /\ phase = "queued"
    /\ now' \in (now + 1)..wake
    /\ phase' = "check"
    /\ UNCHANGED wake

Next == Check \/ Wake \/ (\E f \in BOOLEAN, d \in 0..1 : Status(f, d))
W37BoundedWake == (phase = "queued" /\ now < Deadline) => wake <= Deadline
W38ExpireOnTime == phase = "status" => now < Deadline
W39NoLostWake == phase # "idle"
==================================================================
