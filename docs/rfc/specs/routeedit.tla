--------------------------- MODULE routeedit ---------------------------
(* A host-only edit and one competing write to the same trigger.
   Another trigger already uses the requested host on path "taken".
   A PUT uses resourceVersion so a racing write causes a conflict.
   The other trigger stays fixed: the list and PUT are not atomic. *)
CONSTANTS KeepPath, KeepMethod, Fresh, SameUID, CheckAgain
VARIABLES phase, live, candidate, event
vars == <<phase, live, candidate, event>>

Original == [uid |-> "A", path |-> "orders", verb |-> "POST", host |-> "old"]
Edit(r) == [r EXCEPT !.host = "new",
                     !.path = IF KeepPath THEN @ ELSE "",
                     !.verb = IF KeepMethod THEN @ ELSE "GET"]
Init ==
    /\ phase = "prepared" /\ live = Original
    /\ candidate = Edit(Original) /\ event = "none"

OtherWrite ==
    /\ phase = "prepared"
    /\ event' \in {"move", "collision", "replace"}
    /\ live' = CASE event' = "move" -> [live EXCEPT !.path = "invoices"]
                   [] event' = "collision" -> [live EXCEPT !.path = "taken"]
                   [] event' = "replace" -> [live EXCEPT !.uid = "B"]
    /\ phase' = "conflict"
    /\ UNCHANGED candidate

Retry ==
    /\ phase = "conflict"
    /\ candidate' = IF Fresh THEN Edit(live)
                     ELSE [candidate EXCEPT !.uid = live.uid]
    /\ phase' = IF (SameUID /\ live.uid # Original.uid)
                    \/ (CheckAgain /\ candidate'.path = "taken")
                 THEN "stop" ELSE "retry"
    /\ UNCHANGED <<live, event>>

Write ==
    /\ phase \in {"prepared", "retry"}
    /\ live' = candidate /\ phase' = "saved"
    /\ UNCHANGED <<candidate, event>>

Next == OtherWrite \/ Retry \/ Write
HasPath == live.path # ""
HasMethod == live.verb = "POST"
KeepMove == event = "move" => live.path = "invoices"
KeepReplacement == live.uid = "B" => live.host = "old"
Unique == live.path = "taken" => live.host # "new"
Applied == phase \in {"stop", "saved"} /\ event \in {"none", "move"} => live.host = "new"
========================================================================
