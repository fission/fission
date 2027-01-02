------------------------- MODULE warmdemand -------------------------
EXTENDS Integers
(* One function. Each reconcile observes the current ready count and
   admits a batch while holding the function lock. A worker can succeed
   or fail between passes. Lowering a target does not cancel workers. *)
CONSTANT Fault
VARIABLES ready, running, target, excess, missed
vars == <<ready, running, target, excess, missed>>
Cap == 2
Targets == 1..3
Init == /\ target \in Targets
        /\ ready = 0 /\ running = 0
        /\ excess = FALSE /\ missed = FALSE

Admit ==
    LET reserved == CASE Fault = "ignore" -> 0
                      [] Fault = "double" -> 2 * running
                      [] OTHER -> running
        deficit == target - ready - reserved
        room == IF Fault = "uncapped" THEN 3 ELSE Cap - running
        batch == IF deficit <= 0 THEN 0 ELSE IF deficit < room THEN deficit ELSE room
    IN /\ running' = running + batch
       /\ excess' = (batch > 0 /\ ready + running' > target)
       /\ missed' = (running' < Cap /\ ready + running' < target)
       /\ UNCHANGED <<ready, target>>

Finish == /\ running > 0
          /\ running' = running - 1
          /\ ready' \in {ready, ready + 1}
          /\ UNCHANGED <<target, excess, missed>>
Resize == /\ target' \in Targets
          /\ UNCHANGED <<ready, running, excess, missed>>
LosePod == /\ ready > 0 /\ ready' = ready - 1
           /\ UNCHANGED <<target, running, excess, missed>>
Next == Admit \/ Finish \/ Resize \/ LosePod
NoExcess == ~excess
FillSlots == ~missed
Bounded == running \in 0..Cap
=====================================================================
