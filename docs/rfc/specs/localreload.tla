------------------------ MODULE localreload ------------------------
\* Two slots represent the last good staging directory and a candidate.
\* Recycle slot names only after cleanup. Assume successful filesystem
\* removal and container stop. Direct user mounts are outside this model.
CONSTANT Fault
VARIABLES phase, current, dirs, running, keep, bindings, created
Slots == {"A", "B"}
Other == Slots \ {current}

Init == /\ phase = "setup" /\ current = "A"
        /\ dirs = {current} /\ running = FALSE
        /\ keep \in BOOLEAN /\ bindings = TRUE /\ created = FALSE

\* The Docker engine returned an ID. The start request may be canceled.
Create == /\ phase = "setup"
          /\ phase' = "start" /\ created' = TRUE
          /\ UNCHANGED <<current, dirs, running, keep, bindings>>

Started == /\ phase = "start"
           /\ phase' = "watch" /\ created' = FALSE /\ running' = TRUE
           /\ UNCHANGED <<current, dirs, keep, bindings>>

\* Early setup failure or canceled start. With an independent cleanup
\* context the engine accepts removal of the known ID.
Abort == /\ phase \in {"setup", "start"}
         /\ phase' = "done" /\ dirs' = {}
         /\ bindings' = (Fault = "bindings" /\ keep)
         /\ created' = (Fault = "cancel" /\ created)
         /\ UNCHANGED <<current, running, keep>>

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
        /\ bindings' = (running' \/ (Fault = "bindings" /\ keep))
        /\ UNCHANGED created
        /\ dirs' = IF running' \/ (Fault = "keep" /\ keep) THEN dirs ELSE {}
        /\ phase' = "done"
        /\ UNCHANGED <<current, keep>>

Next == \/ Create \/ Started \/ Abort \/ Exit
        \/ /\ Prepare \/ BuildFailed \/ Stop \/ Publish \/ Reject \/ Restore
           /\ UNCHANGED <<bindings, created>>

BindingLifetime == bindings = (phase # "done" \/ running)
NoAbandonedCreate == phase = "done" => ~created
Isolated == phase = "prepare" => dirs = Slots
Recoverable == phase # "done" => current \in dirs
NoOrphans == phase = "watch" => dirs = {current}
ExitOwnership == phase = "done" => dirs = IF running THEN {current} ELSE {}
=====================================================================
