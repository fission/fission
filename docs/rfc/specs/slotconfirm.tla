------------------------- MODULE slotconfirm -------------------------
\* One identified slot after the executor buffered the address.
\* The response or confirmation reply can be lost. A compensating
\* release, if attempted, is assumed to reach the same executor.
CONSTANTS ExpirePending, GuardTimer, RequireLive
VARIABLES phase, slot, timer
vars == <<phase,slot,timer>>
Init ==
    /\ phase = "address"
    /\ slot = "pending"
    /\ timer = "armed"
Receive ==
    /\ phase = "address"
    /\ phase' \in {"lost","confirm"}
    /\ UNCHANGED <<slot,timer>>
Queue ==
    /\ timer = "armed" /\ timer' = "queued"
    /\ UNCHANGED <<phase,slot>>
Fire ==
    /\ timer = "queued" /\ timer' = "off"
    /\ slot' = IF (slot = "pending" /\ ExpirePending) \/ ~GuardTimer
               THEN "free" ELSE slot
    /\ UNCHANGED phase
Confirm ==
    /\ phase = "confirm"
    /\ phase' = IF RequireLive /\ slot = "free" THEN "done" ELSE "reply"
    /\ slot' = IF slot = "pending" THEN "confirmed" ELSE slot
    /\ timer' = IF timer = "armed" THEN "off" ELSE timer
Reply ==
    /\ phase = "reply"
    /\ phase' \in {"serving","cleanup"}
    /\ UNCHANGED <<slot,timer>>
Release ==
    /\ phase \in {"serving","cleanup"}
    /\ phase' = "done" /\ slot' = "free"
    /\ UNCHANGED timer
Next == Receive \/ Queue \/ Fire \/ Confirm \/ Reply \/ Release
        \/ (phase \in {"lost","done"} /\ UNCHANGED vars)
NoOrphan == ((phase = "lost" /\ timer = "off") \/ phase = "done") => slot = "free"
OwnBeforeDial == phase = "serving" => slot = "confirmed"
======================================================================
