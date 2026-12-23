--------------------------- MODULE purgemark ---------------------------
EXTENDS Naturals
CONSTANT Fault

\* One key and two workers. Each worker marks at most once, so its ID
\* represents a fresh batch token. A new claimant may arrive at any step.
VARIABLES phase, held, mark, claimed, fresh, version, lost
vars == <<phase, held, mark, claimed, fresh, version, lost>>
Workers == {1, 2}

Init == /\ phase = [w \in Workers |-> "ready"]
        /\ held = [w \in Workers |-> 0]
        /\ mark = 0 /\ claimed = FALSE /\ fresh = FALSE /\ version = 1 /\ lost = FALSE

Mark(w) == /\ phase[w] = "ready"
           /\ phase' = [phase EXCEPT ![w] = "check"]
           /\ mark' = IF mark = 0 THEN w ELSE mark
           /\ held' = [held EXCEPT ![w] = mark']
           /\ UNCHANGED <<claimed, fresh, version, lost>>

Check(w) == /\ phase[w] = "check"
            /\ phase' = [phase EXCEPT ![w] = IF claimed THEN "done" ELSE "delete"]
            /\ UNCHANGED <<held, mark, claimed, fresh, version, lost>>

Claim == /\ ~claimed /\ claimed' = TRUE
         /\ UNCHANGED <<phase, held, mark, fresh, version, lost>>

\* Replacement after deletion or TTL expiry restarts the public version.
Write(mode) == /\ claimed /\ ~fresh /\ fresh' = TRUE
               /\ version' = IF mode = "overwrite" THEN version + 1 ELSE 1
               /\ mark' = IF Fault = mode THEN mark ELSE 0
               /\ UNCHANGED <<phase, held, claimed, lost>>

Delete(w) ==
    LET matches == CASE Fault = "blind" -> TRUE
                     [] Fault = "version" -> version = 1
                     [] Fault = "any" -> mark # 0
                     [] OTHER -> mark = held[w]
    IN /\ phase[w] = "delete"
       /\ phase' = [phase EXCEPT ![w] = "done"]
       /\ lost' = (lost \/ (fresh /\ matches))
       /\ mark' = IF matches THEN 0 ELSE mark
       /\ UNCHANGED <<held, claimed, fresh, version>>

Next == Claim \/ Write("overwrite") \/ Write("replace")
        \/ (\E w \in Workers : Mark(w) \/ Check(w) \/ Delete(w))
        \/ UNCHANGED vars

KeepNewWrite == ~lost
========================================================================
