------------------------- MODULE addressowner -------------------------
(* One namespace/name. B replaces A at generation 1. A pinned projection
   of A can have the same UID and generation as its live counterpart.
   Each request resolves successfully unless it follows another request.
   Keep addresses distinct to observe incorrect reuse even if DNS collides. *)
CONSTANTS CacheUID, FlightVersion, RefreshFirst
VARIABLES phase, cache, flight, waiting, answer
vars == <<phase, cache, flight, waiting, answer>>
Live == <<"A", 1, "live">>
Pin == <<"A", 1, "pinned">>
New == <<"B", 1, "live">>
Update == <<"A", 2, "live">>
Targets == {Live, Pin, New, Update}
Key(t) == <<IF CacheUID THEN t[1] ELSE "same", t[2], t[3]>>
Lock(t) == <<t[1], t[2], IF FlightVersion THEN t[3] ELSE "same">>
(* The handler captured generation 1 before the manager observed generation 2. *)
Snapshot(t) == IF t = Update THEN Live ELSE t
Selected(t) == IF RefreshFirst THEN t ELSE Snapshot(t)
Empty == [k \in {Key(t) : t \in Targets} |-> <<"none", 0, "none">>]
Init ==
    /\ phase = "start" /\ cache = Empty /\ flight = Live
    /\ waiting = FALSE /\ answer = <<"none", 0, "none">>
Start ==
    /\ phase = "start" /\ phase' = "running"
    /\ flight' \in Targets
    /\ UNCHANGED <<cache, waiting, answer>>
Join ==
    /\ phase = "running" /\ phase' = "joined"
    /\ waiting' = (Lock(Selected(flight)) = Lock(Pin))
    /\ UNCHANGED <<cache, flight, answer>>
Publish ==
    /\ phase \in {"running","joined"} /\ phase' = "published"
    /\ LET key == Key(Selected(flight))
       IN cache' = [cache EXCEPT ![key] = flight]
    /\ UNCHANGED <<flight, waiting, answer>>
Read ==
    /\ phase = "published" /\ phase' = "read"
    /\ answer' = IF waiting THEN cache[Key(Pin)] ELSE cache[Key(New)]
    /\ UNCHANGED <<cache, flight, waiting>>
Invalidate ==
    /\ phase = "published" /\ phase' = "removed"
    /\ cache' = [cache EXCEPT ![Key(Live)] = <<"none", 0, "none">>]
    /\ UNCHANGED <<flight, waiting, answer>>
Next == Start \/ Join \/ Publish \/ Read \/ Invalidate
        \/ (phase \in {"read","removed"} /\ UNCHANGED vars)
NoReuse == phase = "read" /\ ~waiting => answer \in {<<"none", 0, "none">>,New}
PinnedResult == phase = "read" /\ waiting => answer = Pin
PreserveNew == phase = "removed" /\ flight = New => cache[Key(New)] = New
PublishedUnderTarget == phase = "published" => cache[Key(flight)] = flight
=======================================================================
