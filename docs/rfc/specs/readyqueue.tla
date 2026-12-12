------------------------- MODULE readyqueue -------------------------
EXTENDS Naturals

(* Two consumers compete for at most two distinct warm keys. The FIFO
   emits one signal on the empty-to-nonempty transition. A consumer owns
   that signal until it pops a key or hands the signal back. Client-go
   serializes pushes and pops, including a dirty key reinserted by Done.
   Cancellation includes a deadline. A canceled caller must be able to
   leave even if no producer ever pushes again. *)
CONSTANTS Interruptible, ReturnSignal, Rearm, EmptyOnly
Consumers == {1, 2}
VARIABLES count, signal, state
vars == <<count, signal, state>>
Init == /\ count = 0 /\ signal = FALSE
        /\ state = [i \in Consumers |-> "waiting"]

Push ==
    /\ count < 2
    /\ count' = count + 1
    /\ signal' = (signal \/ count = 0 \/ ~EmptyOnly)
    /\ UNCHANGED state

Acquire(i) ==
    /\ state[i] = "waiting" /\ signal
    /\ signal' = FALSE
    /\ state' = [state EXCEPT ![i] = "owner"]
    /\ UNCHANGED count

Cancel(i) ==
    /\ state[i] \in {"waiting", "owner"}
    /\ state' = [state EXCEPT ![i] =
        IF state[i] = "waiting" /\ ~Interruptible THEN "blocked" ELSE "done"]
    /\ signal' = (signal \/ (state[i] = "owner" /\ ReturnSignal))
    /\ UNCHANGED count

Pop(i) ==
    /\ state[i] = "owner" /\ count > 0
    /\ count' = count - 1
    /\ signal' = (Rearm /\ count > 1)
    /\ state' = [state EXCEPT ![i] = "done"]

Next == Push \/ (\E i \in Consumers : Acquire(i) \/ Cancel(i) \/ Pop(i)) \/ UNCHANGED vars
Q1Cancelable == \A i \in Consumers : state[i] # "blocked"
Q2Reachable == count > 0 => signal \/ (\E i \in Consumers : state[i] = "owner")
Q3Exclusive == \A i \in Consumers : state[i] = "owner" =>
    /\ ~signal /\ count > 0
    /\ \A j \in Consumers \ {i} : state[j] # "owner"
=========================================================================
