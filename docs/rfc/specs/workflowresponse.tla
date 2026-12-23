------------------------ MODULE workflowresponse ------------------------
EXTENDS Naturals

(* One scheduled HTTP attempt with no retries. A function may have
   sent its headers when the worker stops or its deadline expires.
   A store may accept appends after context cancellation. A replacement
   controller retries only if it finds no result. Model the replay
   decision and a Catch route matching only Fission.Timeout. *)
CONSTANTS CheckStop, CheckDeadline
VARIABLES phase, interruption, result, decision
vars == <<phase, interruption, result, decision>>
Init ==
    /\ phase = "request" /\ interruption = "none"
    /\ result = "pending" /\ decision = "none"

Headers ==
    /\ phase = "request" /\ interruption = "none"
    /\ phase' = "body"
    /\ UNCHANGED <<interruption, result, decision>>

Interrupt(reason) ==
    /\ phase \in {"request", "body"} /\ interruption = "none"
    /\ interruption' = reason
    /\ UNCHANGED <<phase, result, decision>>

ReadError ==
    /\ phase \in {"request", "body"} /\ interruption # "none"
    /\ result' = CASE interruption = "stop" /\ (phase = "request" \/ CheckStop) -> "pending"
                    [] interruption = "deadline" /\ (phase = "request" \/ CheckDeadline) -> "timeout"
                    [] OTHER -> "functionError"
    /\ phase' = "reconcile"
    /\ UNCHANGED <<interruption, decision>>

Reconcile ==
    /\ phase = "reconcile"
    /\ decision' = CASE result = "pending" -> "replay"
                      [] result = "timeout" -> "catch"
                      [] OTHER -> "fail"
    /\ phase' = "done"
    /\ UNCHANGED <<interruption, result>>

Next == Headers \/ (\E r \in {"stop", "deadline", "disconnect"} : Interrupt(r))
        \/ ReadError \/ Reconcile \/ UNCHANGED vars
W22ShutdownReplay == (phase = "done" /\ interruption = "stop") => decision = "replay"
W23CatchTimeout == (phase = "done" /\ interruption = "deadline") => decision = "catch"
W24DisconnectFails == (phase = "done" /\ interruption = "disconnect") => decision = "fail"
=========================================================================
