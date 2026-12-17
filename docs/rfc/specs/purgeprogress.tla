------------------------- MODULE purgeprogress -------------------------
EXTENDS Naturals
CONSTANT Steal

\* Last live key, no more writes or claims. A worker may disappear after
\* marking. At least one worker survives and keeps taking steps.
Workers == {1, 2}
VARIABLES live, mark, pending, active, missed
vars == <<live, mark, pending, active, missed>>

Init == /\ live = TRUE /\ mark = 0 /\ missed = FALSE
        /\ pending = [w \in Workers |-> 0]
        /\ active = Workers

Reserve(w) ==
    /\ pending[w] = 0
    /\ mark' = IF Steal \/ mark = 0 THEN w ELSE mark
    /\ pending' = [pending EXCEPT ![w] = mark']
    /\ UNCHANGED <<live, active, missed>>

Remove(w) ==
    /\ pending[w] # 0
    /\ live' = (pending[w] # mark)
    /\ missed' = live'
    /\ pending' = [pending EXCEPT ![w] = 0]
    /\ UNCHANGED <<active, mark>>

Step(w) == live /\ w \in active /\ (Reserve(w) \/ Remove(w))

Crash(w) == /\ active = Workers
            /\ active' = active \ {w}
            /\ UNCHANGED <<live, mark, pending, missed>>

Next == \E w \in Workers : Step(w) \/ Crash(w)
Spec == Init /\ [][Next]_vars /\ (\A w \in Workers : WF_vars(Step(w)))
Finish == <>~live
NoMiss == ~missed
========================================================================
