-------------------------- MODULE tenantrefresh --------------------------
(* The same informer feeds an old onboarding callback, a full refresh
   and the refresh triggered by a membership change. Both the callback
   and the older refresh can run before or after the cache transition.
   A terminating object stays in the cache until finalizers complete. *)
CONSTANTS Serialize, Validate, FilterTerminating, Notify
VARIABLES cache, live, pending, reads
vars == <<cache,live,pending,reads>>
Writers == {"onboard","refresh","latest"}
Init ==
    /\ cache = "live" /\ live = TRUE
    /\ pending = {"onboard","refresh"}
    /\ reads = [w \in Writers |-> "idle"]
Change ==
    /\ cache = "live" /\ cache' \in {"gone","terminating"}
    /\ pending' = IF Notify \/ cache' = "gone" THEN pending \cup {"latest"} ELSE pending
    /\ UNCHANGED <<live,reads>>
Read(w) ==
    /\ w \in pending
    /\ ~Serialize \/ (\A other \in Writers : reads[other] = "idle")
    /\ reads' = [reads EXCEPT ![w] = IF w = "onboard" /\ ~Validate THEN "live" ELSE cache]
    /\ pending' = pending \ {w}
    /\ UNCHANGED <<cache,live>>
Commit(w) ==
    /\ reads[w] # "idle"
    /\ live' = IF w = "onboard"
               THEN (live \/ reads[w] = "live")
               ELSE (reads[w] = "live" \/ (reads[w] = "terminating" /\ ~FilterTerminating))
    /\ reads' = [reads EXCEPT ![w] = "idle"]
    /\ UNCHANGED <<cache,pending>>
Done == cache # "live" /\ pending = {} /\ (\A w \in Writers : reads[w] = "idle")
Next == Change \/ (\E w \in Writers : Read(w) \/ Commit(w)) \/ (Done /\ UNCHANGED vars)
Converged == Done => ~live
Retained == cache = "live" => live
============================================================================
