------------------------- MODULE readywrite -------------------------
(* Two pool callbacks. The first served revision A. At most one other
   writer intervenes during its conditional update. A second callback
   for a replacement must be able to complete independently. *)
CONSTANT Fault
VARIABLES phase, change, owner, ready, joined, stale, wrote
vars == <<phase, change, owner, ready, joined, stale, wrote>>
Init ==
    /\ phase = "cached" /\ change = "none" /\ owner = "A"
    /\ ready = FALSE /\ joined = FALSE /\ stale = FALSE /\ wrote = FALSE
Compete ==
    /\ phase = "cached" /\ change = "none"
    /\ change' \in {"metadata","replacement","failure","deletion","generation"}
    /\ owner' = IF change' \in {"replacement","generation"} THEN "B" ELSE "A"
    /\ UNCHANGED <<phase,ready,joined,stale,wrote>>
Join ==
    /\ phase # "done" /\ ~joined /\ change # "none"
    /\ joined' = TRUE
    /\ ready' = (ready \/ (owner = "B" /\ Fault # "key"))
    /\ UNCHANGED <<phase,change,owner,stale,wrote>>
Conflict ==
    /\ phase = "cached" /\ change # "none" /\ Fault # "version"
    /\ phase' = IF Fault = "drop" THEN "done" ELSE "live"
    /\ UNCHANGED <<change,owner,ready,joined,stale,wrote>>
Eligible == change \in {"none","metadata"}
Finish ==
    /\ phase = "live" \/ (phase = "cached" /\ (change = "none" \/ Fault = "version"))
    /\ phase' = "done"
    /\ wrote' = (phase = "cached" \/ Eligible \/ Fault = "recheck")
    /\ stale' = (wrote' /\ ~Eligible)
    /\ ready' = (ready \/ wrote')
    /\ UNCHANGED <<change,owner,joined>>
Next == Compete \/ Join \/ Conflict \/ Finish
Spec == Init /\ [][Next]_vars /\ WF_vars(Next)
OnlyServed == ~stale
Recovered == phase = "done" /\ Eligible => wrote
Independent == owner = "B" /\ joined /\ change # "none" => ready
Settles == <>(phase = "done")
=====================================================================
