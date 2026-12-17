------------------------- MODULE poolownership -------------------------
(* Two environments share image X in one function namespace. Environment
   A also has a plain pool and image Y. Each queue holds at most one
   namespace/name, which can be reused before the worker reads the pod.
   Claim is atomic after that read (see poolclaim for the version check).
   Reap observes a single cache snapshot after all image pools have aged. *)
CONSTANTS CheckQueue, CheckEnv, CheckImage, KeepOnError
Pools == {<<"A","plain">>, <<"A","X">>, <<"A","Y">>, <<"B","X">>}
Images == {p \in Pools : p[2] # "plain"}
VARIABLES owner, queued, state, claimed, phase, survivors
vars == <<owner, queued, state, claimed, phase, survivors>>
Init ==
    /\ owner \in Pools /\ queued = {owner} /\ state = "warm"
    /\ claimed = {} /\ phase = "live" /\ survivors = Pools
Replace ==
    /\ phase = "live"
    /\ state = "warm" /\ owner' \in Pools \ queued
    /\ queued' = queued \cup {owner'}
    /\ UNCHANGED <<state, claimed, survivors, phase>>
Claim(p) ==
    /\ phase = "live"
    /\ state = "warm" /\ p \in queued
    /\ (~CheckQueue \/ p = owner)
    /\ state' = "specialized" /\ claimed' = {p}
    /\ UNCHANGED <<owner, queued, phase, survivors>>
Terminate ==
    /\ phase = "live"
    /\ state = "specialized" /\ state' = "terminated"
    /\ UNCHANGED <<owner, queued, claimed, phase, survivors>>
Matches(p) ==
    /\ (~CheckEnv \/ p[1] = owner[1])
    /\ (~CheckImage \/ p[2] = owner[2])
Scan(ok) ==
    /\ phase = "live"
    /\ phase' = IF ok THEN "listed" ELSE "error"
    /\ survivors' = {p \in Pools : p \notin Images
                        \/ (~ok /\ KeepOnError)
                        \/ (ok /\ state = "specialized" /\ Matches(p))}
    /\ UNCHANGED <<owner, queued, state, claimed>>
Next ==
    \/ Replace \/ Terminate \/ (\E p \in Pools : Claim(p))
    \/ (\E ok \in BOOLEAN : Scan(ok))
    \/ /\ phase # "live" /\ UNCHANGED vars
ClaimOwnPool == claimed \subseteq {owner}
KeepServing == state = "specialized" => owner \in survivors
ReapUnused == phase = "listed" => survivors \cap Images \subseteq
    (IF state = "specialized" THEN {owner} ELSE {})
KeepUncertain == phase = "error" => survivors = Pools
KeepPlain == Pools \ Images \subseteq survivors
========================================================================
