------------------------- MODULE workflowdelivery -------------------------
EXTENDS Naturals

(* All attempts invoke the same function. The function records one effect
   per key, atomically with recording that key. Model two deliveries in
   either order, including redelivery after unrelated log progress.
   Region 0 and branch 0 denote the main flow. Nonzero regions are two
   entries into one fan-out. Tuple fields model delimiter-free components.
   This checks the identity contract, not atomicity of user storage. *)
CONSTANT Mode
Attempts == {<<r, g, b, s, n>> :
             r \in 1..2, g \in 0..2, b \in 0..2, s \in 1..2, n \in 1..2}
Valid == {a \in Attempts : (a[2] = 0) = (a[3] = 0)}
Key(a, head) ==
    CASE Mode = "legacy" -> <<a[1], a[3], a[5]>>
      [] Mode = "noRegion" -> <<a[1], a[3], a[4], a[5]>>
      [] Mode = "head" -> <<a, head>>
      [] OTHER -> a

VARIABLES delivered, keys, duplicate, suppressed, head, count
vars == <<delivered, keys, duplicate, suppressed, head, count>>
Init ==
    /\ delivered = {} /\ keys = {} /\ head = 1 /\ count = 0
    /\ duplicate = FALSE /\ suppressed = FALSE
Deliver(a) ==
    /\ count < 2
    /\ LET k == Key(a, head)
       IN /\ suppressed' = (a \notin delivered /\ k \in keys)
          /\ duplicate' = (a \in delivered /\ k \notin keys)
          /\ keys' = keys \cup {k}
    /\ delivered' = delivered \cup {a}
    /\ count' = count + 1
    /\ UNCHANGED head
Advance ==
    /\ head = 1 /\ head' = 2
    /\ UNCHANGED <<delivered, keys, duplicate, suppressed, count>>
Next == (\E a \in Valid : Deliver(a)) \/ Advance \/ UNCHANGED vars
W20DistinctAttempts == ~suppressed
W21StableRedelivery == ~duplicate
=========================================================================
