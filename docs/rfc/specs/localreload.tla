------------------------ MODULE localreload ------------------------
\* Two slots represent the last good staging directory and a candidate.
\* Recycle slot names only after cleanup. Assume successful filesystem
\* removal and container stop. Direct user mounts are outside this model.
CONSTANT Fault
VARIABLES phase, current, dirs, running, keep
Slots == {"A", "B"}
Other == Slots \ {current}

Init == /\ phase = "watch" /\ current = "A"
        /\ dirs = {current} /\ running = TRUE
        /\ keep \in BOOLEAN

Prepare == /\ phase = "watch"
           /\ dirs' = IF Fault = "reuse" THEN dirs ELSE Slots
           /\ phase' = "prepare"
           /\ UNCHANGED <<current, running, keep>>

BuildFailed == /\ phase = "prepare"
               /\ dirs' = IF Fault = "lostCleanup" THEN dirs ELSE {current}
               /\ phase' = "watch"
               /\ UNCHANGED <<current, running, keep>>

Stop == /\ phase = "prepare"
        /\ running' = FALSE
        /\ dirs' = IF Fault = "early" THEN Other ELSE dirs
        /\ phase' = "launch"
        /\ UNCHANGED <<current, keep>>

Publish == /\ phase = "launch"
           /\ current' \in Other
           /\ dirs' = Other
           /\ running' = TRUE
           /\ phase' = "watch"
           /\ UNCHANGED keep

Reject == /\ phase = "launch"
          /\ dirs' = dirs \ Other
          /\ phase' = "restore"
          /\ UNCHANGED <<current, running, keep>>

Restore == /\ phase = "restore"
           /\ running' \in BOOLEAN
           /\ phase' = "watch"
           /\ UNCHANGED <<current, dirs, keep>>

Exit == /\ phase = "watch"
        /\ running' = (running /\ keep)
        /\ dirs' = IF running' \/ (Fault = "keep" /\ keep) THEN dirs ELSE {}
        /\ phase' = "done"
        /\ UNCHANGED <<current, keep>>

Next == Prepare \/ BuildFailed \/ Stop \/ Publish \/ Reject \/ Restore \/ Exit
Isolated == phase = "prepare" => dirs = Slots
Recoverable == phase # "done" => current \in dirs
NoOrphans == phase = "watch" => dirs = {current}
ExitOwnership == phase = "done" => dirs = IF running THEN {current} ELSE {}
=====================================================================
