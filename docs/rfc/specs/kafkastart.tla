----------------------- MODULE kafkastart -----------------------
EXTENDS Integers
(* Two assigned partitions, each with one historical record.
   Either may have a committed backlog at offset 0. A failed
   commit can leave any subset of new offsets missing. After
   readiness a crash loses all local marks and an offline publish
   advances both tails to 2. Retention and outside writers excluded. *)
CONSTANT Fault
Parts == {1, 2}
Missing == -1
VARIABLES initial, saved, target, phase, resume
vars == <<initial, saved, target, phase, resume>>
Expected == [p \in Parts |-> IF initial[p] = Missing THEN 1 ELSE initial[p]]
Init ==
    /\ initial \in [Parts -> {Missing, 0}]
    /\ saved = initial /\ target = initial /\ resume = initial
    /\ phase = "setup"
Setup ==
    /\ phase = "setup"
    /\ target' = IF Fault = "overwrite" THEN [p \in Parts |-> 1] ELSE Expected
    /\ phase' = "commit"
    /\ UNCHANGED <<initial, saved, resume>>
Commit ==
    /\ phase = "commit" /\ phase' = "verify"
    /\ \E ok \in SUBSET Parts :
        saved' = [p \in Parts |-> IF p \in ok THEN target[p] ELSE saved[p]]
    /\ UNCHANGED <<initial, target, resume>>
Verify ==
    /\ phase = "verify"
    /\ phase' = IF Fault = "blind" \/ saved = target
                   \/ (Fault = "one" /\ saved[1] = target[1])
                THEN "ready" ELSE "abort"
    /\ UNCHANGED <<initial, target, saved, resume>>
CrashAndRestart ==
    /\ phase = "ready" /\ phase' = "restart"
    /\ resume' = [p \in Parts |-> IF saved[p] = Missing THEN 2 ELSE saved[p]]
    /\ UNCHANGED <<initial, target, saved>>
Next == Setup \/ Commit \/ Verify \/ CrashAndRestart
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Preserve == \A p \in Parts : initial[p] # Missing => saved[p] = initial[p]
NoSkip == phase = "restart" => resume = Expected
Ready == phase = "ready" => saved = Expected
Progress == phase = "abort" => saved # Expected
Terminates == <>(phase \in {"abort", "restart"})
=================================================================
