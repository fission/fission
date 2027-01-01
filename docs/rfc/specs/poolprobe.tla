-------------------------- MODULE poolprobe --------------------------
EXTENDS Integers

(* One replacement pod, two opportunities for kubelet to probe it.
   The first can occur before the HTTP server listens. The next can
   succeed even after a failed first attempt. Each observation includes
   a fresh runtime readiness bit. Other claim prerequisites are assumed
   satisfied. Slots describe opportunities, not wall-clock guarantees.
   This models eligibility for the warm queue, never traffic admission. *)
CONSTANTS DelayFirst, TrustRunning, StopOnFailure
VARIABLES slot, listening, runtime, probed, eligible
vars == <<slot, listening, runtime, probed, eligible>>

Init ==
    /\ slot = 0
    /\ listening = FALSE /\ runtime = FALSE
    /\ probed = FALSE /\ eligible = FALSE

Observe ==
    /\ slot < 2
    /\ slot' = slot + 1
    /\ listening' \in BOOLEAN /\ runtime' \in BOOLEAN
    /\ probed' = IF slot = 0 THEN ~DelayFirst
                 ELSE ~(StopOnFailure /\ probed /\ ~listening)
    /\ eligible' = (runtime' /\ (TrustRunning \/ (probed' /\ listening')))

Next == Observe \/ UNCHANGED vars
P1Gate == eligible => (runtime /\ probed /\ listening)
P2First == (slot = 1 /\ runtime /\ listening) => eligible
P3Retry == (slot = 2 /\ runtime /\ listening) => eligible
======================================================================
