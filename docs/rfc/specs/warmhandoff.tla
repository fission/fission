---------------------- MODULE warmhandoff ----------------------
CONSTANTS CloseGate, CheckSchedule, CancelWork, JoinWork
VARIABLES phase, timer, callback, valid, worker, bad
vars == <<phase, timer, callback, valid, worker, bad>>

\* A timer can fire before Stop and enter the callback after Stop.
Init == /\ phase = "leader" /\ timer = "armed" /\ valid = TRUE
        /\ callback = FALSE /\ worker = "idle" /\ bad = "none"

Fire == /\ timer = "armed" /\ timer' = "queued"
        /\ UNCHANGED <<phase,callback,valid,worker,bad>>
Retire == /\ valid /\ valid' = FALSE
          /\ timer' = IF timer = "armed" THEN "off" ELSE timer
          /\ UNCHANGED <<phase,callback,worker,bad>>
Enter == /\ timer = "queued" /\ timer' = "off"
         /\ callback' = (phase = "leader" \/ ~CloseGate)
         /\ bad' = IF callback' /\ phase # "leader" THEN "late" ELSE bad
         /\ UNCHANGED <<phase,valid,worker>>
ReadDone == /\ callback /\ callback' = FALSE
            /\ LET start == phase = "leader" /\ (valid \/ ~CheckSchedule)
               IN /\ worker' = IF start THEN "running" ELSE worker
                  /\ bad' = IF start /\ ~valid THEN "retired" ELSE bad
            /\ UNCHANGED <<phase,timer,valid>>
Stop == /\ phase = "leader" /\ phase' = "draining"
        /\ timer' = IF timer = "armed" THEN "off" ELSE timer
        /\ valid' = FALSE
        /\ worker' = IF CancelWork /\ worker = "running" THEN "cancelled" ELSE worker
        /\ UNCHANGED <<callback,bad>>
Finish == /\ worker # "idle" /\ worker' = "idle"
          /\ bad' = IF worker = "running" /\ phase # "leader" THEN "write" ELSE bad
          /\ UNCHANGED <<phase,timer,callback,valid>>
Handoff == /\ phase = "draining" /\ phase' = "successor"
           /\ (~JoinWork \/ (~callback /\ worker = "idle"))
           /\ UNCHANGED <<timer,callback,valid,worker,bad>>
Next == Fire \/ Retire \/ Enter \/ ReadDone \/ Stop \/ Finish \/ Handoff
        \/ /\ phase = "successor" /\ UNCHANGED vars
NoLateEntry == bad # "late"
NoRevival == bad # "retired"
NoLateWrite == bad # "write"
Drained == phase = "successor" => ~callback /\ worker = "idle"
================================================================
