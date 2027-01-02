------------------------- MODULE benchprobe -------------------------
EXTENDS Naturals, Sequences
(* One tick per attempt, including the wait before the next attempt.
   "late" represents a complete response after the context expired.
   The history is a reference trace, independent of the timer. *)
CONSTANT Fault
VARIABLES history, origin, phase, latency
vars == <<history, origin, phase, latency>>
Outcomes == {"404", "disconnect", "5xx", "partial", "redirect", "ok", "late"}
Limit == 4
Init == /\ history = <<>>
        /\ origin = 0
        /\ phase = "waiting"
        /\ latency = 0

Attempt(r) ==
    LET i == Len(history) + 1
        skip == r = "404" \/ (Fault = "reset" /\ r = "disconnect")
        start == IF origin = 0 /\ ~skip THEN i ELSE origin
        accept == r = "ok" \/ (Fault = r /\ r \in {"partial", "redirect", "late"})
    IN /\ phase = "waiting"
       /\ history' = Append(history, r)
       /\ origin' = start
       /\ phase' = CASE accept -> "sample"
                     [] r = "late" \/ i = Limit -> "timeout"
                     [] OTHER -> "waiting"
       /\ latency' = IF accept THEN i + 1 - start ELSE 0

Next == \E r \in Outcomes : Attempt(r)
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Direct == phase = "sample" => history[Len(history)] = "ok"
Timed == phase = "sample" =>
    \E i \in 1..Len(history) :
        /\ history[i] # "404"
        /\ \A j \in 1..(i-1) : history[j] = "404"
        /\ latency = Len(history) + 1 - i
Complete == phase = "timeout" => latency = 0 /\ "ok" \notin {history[i] : i \in 1..Len(history)}
Terminates == <>(phase # "waiting")
=====================================================================
