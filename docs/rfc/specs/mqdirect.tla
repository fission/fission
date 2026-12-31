----------------------- MODULE mqdirect -----------------------
EXTENDS Naturals
(* One event, one retry. Each attempt receives an independent status.
   A redirect destination can return 200 even when the function did not.
   Assume HTTP attempts return and the configured error topic accepts. *)
CONSTANT Fault
VARIABLES provider, attempts, status, phase
vars == <<provider, attempts, status, phase>>
Accepted == status = 200 \/ (provider = "statestore" /\ status = 204)

Init ==
    /\ provider \in {"kafka", "statestore"}
    /\ attempts = 0 /\ status = 0 /\ phase = "invoke"

Invoke ==
    /\ phase = "invoke" /\ attempts' = attempts + 1
    /\ status' \in {200, 204, 302, 307, 500}
    /\ phase' = "classify" /\ UNCHANGED provider

Classify ==
    /\ phase = "classify"
    /\ phase' = CASE Accepted -> "success"
                  [] status \in {302, 307} /\ Fault = "follow" -> "destination"
                  [] status \in {302, 307} /\ Fault = "accept" -> "success"
                  [] attempts < 2 -> "invoke"
                  [] OTHER -> "error"
    /\ UNCHANGED <<provider, attempts, status>>

Follow ==
    /\ phase = "destination" /\ phase' = "success"
    /\ UNCHANGED <<provider, attempts, status>>

Next == Invoke \/ Classify \/ Follow
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Direct == phase # "destination"
Success == phase = "success" => Accepted
Exhausted == phase = "error" => (~Accepted /\ attempts = 2)
Bounded == attempts <= 2
Terminates == <>(phase \in {"success", "error"})
===============================================================
