----------------------------- MODULE fnfinal -----------------------------
(* One add or removal and one concurrent change between the cache
   observation and the API write. A live retry sees the new state.
   The Function has a field absent from the executor's Go type. *)
CONSTANT Fault
VARIABLES phase, edit, desired, held, other, field
vars == <<phase,edit,desired,held,other,field>>
Init ==
    /\ phase = "cached" /\ edit = "none"
    /\ desired \in BOOLEAN /\ held = ~desired
    /\ other = FALSE /\ field = TRUE
Compete ==
    /\ phase = "cached" /\ edit = "none"
    /\ edit' \in {"foreign","replacement","generation","deletion"}
    /\ other' = (edit' = "foreign")
    /\ UNCHANGED <<phase,desired,held,field>>
Conflict ==
    /\ phase = "cached" /\ edit # "none" /\ Fault # "version"
    /\ phase' = IF Fault = "drop" THEN "done" ELSE "live"
    /\ UNCHANGED <<edit,desired,held,other,field>>
Current == edit \in {"none","foreign"}
Apply ==
    /\ phase = "live" \/ (phase = "cached" /\ (edit = "none" \/ Fault = "version"))
    /\ phase' = "done"
    /\ LET write == phase = "cached" \/ Current \/ Fault = "owner"
       IN /\ held' = IF write THEN desired ELSE held
          /\ other' = (other /\ (~write \/ phase = "live"))
          /\ field' = (field /\ (~write \/ Fault # "full"))
    /\ UNCHANGED <<edit,desired>>
Next == Compete \/ Conflict \/ Apply
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
PreserveSpec == field
KeepOther == edit = "foreign" => other
SkipStale == ~Current => held # desired
Converge == phase = "done" /\ Current => held = desired
Terminates == <>(phase = "done")
==========================================================================
