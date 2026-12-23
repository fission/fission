------------------------- MODULE poolrelease -------------------------
EXTENDS Naturals, FiniteSets
\* One address, two distinct server IDs and at most one pod replacement.
\* The legacy release may arrive even when no legacy request remains.
CONSTANTS ConsumeOnce, CheckOwner, ProtectIdentified
VARIABLES pod, issued, owners, ids, active, anonymous
vars == <<pod, issued, owners, ids, active, anonymous>>
Init ==
    /\ pod = 1 /\ issued = {} /\ owners = {} /\ ids = {}
    /\ active \in {0,1} /\ anonymous = active
Admit(i) ==
    /\ i \notin issued
    /\ issued' = issued \cup {i}
    /\ owners' = owners \cup {i}
    /\ ids' = ids \cup {i}
    /\ active' = active + 1
    /\ UNCHANGED <<pod,anonymous>>
Replace ==
    /\ pod = 1 /\ pod' = 2
    /\ owners' = {} /\ ids' = {} /\ active' \in {0,1}
    /\ anonymous' = active'
    /\ UNCHANGED issued
Release(i) ==
    /\ i \in issued
    /\ owners' = owners \ {i}
    /\ ids' = IF ConsumeOnce THEN ids \ {i} ELSE ids
    /\ active' = IF active > 0 /\ (i \in ids \/ ~CheckOwner)
                 THEN active - 1 ELSE active
    /\ UNCHANGED <<pod,issued,anonymous>>
Legacy ==
    /\ active' = IF active > (IF ProtectIdentified THEN Cardinality(ids) ELSE 0)
                 THEN active - 1 ELSE active
    /\ anonymous' = 0
    /\ UNCHANGED <<pod,issued,owners,ids>>
Next == Replace \/ Legacy \/ (\E i \in {1,2} : Admit(i) \/ Release(i))
NoForeignRelease == active >= Cardinality(owners)
Tracked == ids = owners /\ active = Cardinality(owners) + anonymous
======================================================================
