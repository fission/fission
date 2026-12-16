------------------------ MODULE executorha ------------------------
CONSTANTS SeparateReadiness, CheckLeader, CheckSync, CompareOwner, CompareVersion
VARIABLES holder, synced, endpoint, cleanup, bad
vars == <<holder,synced,endpoint,cleanup,bad>>
Pods == {"A","B"}

Init == /\ holder = "A" /\ synced = {} /\ endpoint = "none"
        /\ cleanup = "idle" /\ bad = "none"
Sync == /\ holder \in Pods /\ synced' = synced \cup {holder}
        /\ UNCHANGED <<holder,endpoint,cleanup,bad>>
Publish(p) ==
    /\ (p = holder \/ ~CheckLeader)
    /\ (p \in synced \/ ~CheckSync)
    /\ endpoint' = p
    /\ bad' = IF p # holder THEN "standby"
              ELSE IF p \notin synced THEN "cold" ELSE bad
    /\ UNCHANGED <<holder,synced,cleanup>>
Release ==
    /\ holder = "A" /\ holder' = "none" /\ cleanup' = "pending"
    /\ UNCHANGED <<synced,endpoint,bad>>
Elect ==
    /\ holder = "none" /\ holder' = "B"
    /\ UNCHANGED <<synced,endpoint,cleanup,bad>>
\* Only one handoff. A change in endpoint after the read implies a new RV.
ReadOld ==
    /\ cleanup = "pending"
    /\ cleanup' = IF endpoint = "A" \/ ~CompareOwner THEN endpoint ELSE "done"
    /\ UNCHANGED <<holder,synced,endpoint,bad>>
Withdraw ==
    /\ cleanup \in Pods \cup {"none"} /\ cleanup' = "done"
    /\ endpoint' = IF endpoint = cleanup \/ ~CompareVersion THEN "none" ELSE endpoint
    /\ bad' = IF endpoint = "B" /\ endpoint' = "none" THEN "lost" ELSE bad
    /\ UNCHANGED <<holder,synced>>
Next == Sync \/ Release \/ Elect \/ ReadOld \/ Withdraw \/ (\E p \in Pods : Publish(p))
Active == endpoint = holder /\ holder \in synced
Ready(p) == IF p = holder THEN Active ELSE SeparateReadiness /\ holder \in Pods
RolloutReady == Active => \A p \in Pods : Ready(p)
NoStandby == bad # "standby"
AfterSync == bad # "cold"
PreserveLeader == bad # "lost"
===================================================================
