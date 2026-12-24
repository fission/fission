------------------------ MODULE executorha ------------------------
CONSTANTS SeparateReadiness, CheckLeader, CheckSync, CompareOwner, CompareVersion, RepairDrift
VARIABLES holder, synced, endpoint, cleanup, bad, drift
vars == <<holder,synced,endpoint,cleanup,bad,drift>>
Pods == {"A","B"}

Init == /\ holder = "A" /\ synced = {} /\ endpoint = "none"
        /\ cleanup = "idle" /\ bad = "none" /\ drift = FALSE
Sync == /\ holder \in Pods /\ synced' = synced \cup {holder}
        /\ UNCHANGED <<holder,endpoint,cleanup,bad,drift>>
Publish(p) ==
    /\ (p = holder \/ ~CheckLeader)
    /\ (p \in synced \/ ~CheckSync)
    /\ endpoint' = p
    /\ drift' = (drift /\ endpoint = p /\ ~RepairDrift)
    /\ bad' = IF p # holder THEN "standby"
              ELSE IF p \notin synced THEN "cold"
              ELSE IF drift' THEN "unusable" ELSE bad
    /\ UNCHANGED <<holder,synced,cleanup>>
Drift ==
    /\ endpoint \in Pods /\ ~drift /\ drift' = TRUE
    /\ UNCHANGED <<holder,synced,endpoint,cleanup,bad>>
Release ==
    /\ holder = "A" /\ holder' = "none" /\ cleanup' = "pending"
    /\ UNCHANGED <<synced,endpoint,bad,drift>>
Elect ==
    /\ holder = "none" /\ holder' = "B"
    /\ UNCHANGED <<synced,endpoint,cleanup,bad,drift>>
\* Only one handoff. A change in endpoint after the read implies a new RV.
ReadOld ==
    /\ cleanup = "pending"
    /\ cleanup' = IF endpoint = "A" \/ ~CompareOwner THEN endpoint ELSE "done"
    /\ UNCHANGED <<holder,synced,endpoint,bad,drift>>
Withdraw ==
    /\ cleanup \in Pods \cup {"none"} /\ cleanup' = "done"
    /\ endpoint' = IF endpoint = cleanup \/ ~CompareVersion THEN "none" ELSE endpoint
    /\ drift' = (drift /\ endpoint' # "none")
    /\ bad' = IF endpoint = "B" /\ endpoint' = "none" THEN "lost" ELSE bad
    /\ UNCHANGED <<holder,synced>>
Next == Drift \/ Sync \/ Release \/ Elect \/ ReadOld \/ Withdraw \/ (\E p \in Pods : Publish(p))
Active == ~drift /\ endpoint = holder /\ holder \in synced
Ready(p) == IF p = holder THEN Active ELSE SeparateReadiness /\ holder \in Pods
RolloutReady == Active => \A p \in Pods : Ready(p)
NoStandby == bad # "standby"
AfterSync == bad # "cold"
RouteRepaired == bad # "unusable"
PreserveLeader == bad # "lost"
===================================================================
