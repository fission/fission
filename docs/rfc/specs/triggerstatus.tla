------------------------ MODULE triggerstatus ------------------------
EXTENDS Naturals
(* A delayed admission or rejection for trigger A at generation 1.
   The API can replace, edit or delete it and another writer can append
   a condition. Each event occurs at most once, so the default retry
   budget suffices. Resource versions model equality, not numeric order.
   Correct mux selection and transport failures are outside this model. *)
CONSTANT Fault
VARIABLES live, foreign, seen, phase, wrong, lost
vars == <<live, foreign, seen, phase, wrong, lost>>
Original == << "A", 1, FALSE >>
Version == <<live, foreign>>
Init ==
    /\ live = Original /\ foreign = FALSE
    /\ seen = <<Original, FALSE>> /\ phase = "patch"
    /\ wrong = FALSE /\ lost = FALSE
Change ==
    /\ phase # "done" /\ live = Original
    /\ live' \in {<<"B",1,FALSE>>, <<"A",2,FALSE>>, <<"A",1,TRUE>>}
    /\ UNCHANGED <<foreign, seen, phase, wrong, lost>>
OtherWriter ==
    /\ phase # "done" /\ ~foreign /\ foreign' = TRUE
    /\ UNCHANGED <<live, seen, phase, wrong, lost>>
Patch ==
    /\ phase = "patch"
    /\ IF seen # Version /\ Fault # "blind"
       THEN /\ phase' = IF Fault = "drop" THEN "done" ELSE "read"
            /\ UNCHANGED <<wrong, lost>>
       ELSE /\ phase' = "done"
            /\ wrong' = (live # Original)
            /\ lost' = (foreign /\ (~seen[2] \/ Fault = "overwrite"))
    /\ UNCHANGED <<live, foreign, seen>>
Refresh ==
    /\ phase = "read" /\ seen' = Version
    /\ LET current == /\ (live[1] = "A" \/ Fault = "uid")
                      /\ (live[2] = 1 \/ Fault = "generation")
                      /\ (~live[3] \/ Fault = "delete")
       IN phase' = IF current THEN "patch" ELSE "done"
    /\ UNCHANGED <<live, foreign, wrong, lost>>
Next == Change \/ OtherWriter \/ Patch \/ Refresh
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
Current == ~wrong
Preserve == ~lost
Retry == (phase = "done" /\ live = Original) => seen = Version
Terminates == <>(phase = "done")
======================================================================
