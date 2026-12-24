----------------------- MODULE poolplacement -----------------------
(* A Function and its Environment share a resource namespace.
   The default namespace may send its pods to a separate namespace.
   Cleanup of Service A can race a replacement B before or after
   reading the Service. A replacement can also be a selector update. *)
CONSTANTS ResolvePod, ResolveService, CheckOwner, GuardDelete
VARIABLES resource, dedicated, omitted, pod, svcNS, owner, observed, phase, replaced
vars == <<resource,dedicated,omitted,pod,svcNS,owner,observed,phase,replaced>>
Workload(ns) == IF dedicated /\ ns = "default" THEN "functions" ELSE ns
Init ==
    /\ resource \in {"default","team"} /\ dedicated \in BOOLEAN /\ omitted \in BOOLEAN
    /\ pod = "pending" /\ svcNS = "unset" /\ owner = "none"
    /\ observed = "none" /\ phase = "create" /\ replaced = FALSE
Create ==
    /\ phase = "create"
    /\ svcNS' = Workload(IF ResolveService \/ ~omitted THEN resource ELSE "")
    /\ owner' = "A" /\ phase' = "read"
    /\ UNCHANGED <<resource,dedicated,omitted,pod,observed,replaced>>
CleanupPod ==
    /\ pod = "pending"
    /\ LET lookup == IF ResolvePod THEN Workload(resource) ELSE Workload("default")
       IN pod' = IF lookup = Workload(resource) THEN "queued" ELSE "missed"
    /\ UNCHANGED <<resource,dedicated,omitted,svcNS,owner,observed,phase,replaced>>
Read ==
    /\ phase = "read" /\ observed' = owner /\ phase' = "delete"
    /\ UNCHANGED <<resource,dedicated,omitted,pod,svcNS,owner,replaced>>
Replace ==
    /\ owner = "A" /\ phase \in {"read","delete"}
    /\ owner' = "B" /\ replaced' = TRUE
    /\ UNCHANGED <<resource,dedicated,omitted,pod,svcNS,observed,phase>>
Delete ==
    /\ phase = "delete" /\ phase' = "done"
    /\ owner' = IF (~CheckOwner \/ observed = "A") /\ (~GuardDelete \/ observed = owner)
                THEN "none" ELSE owner
    /\ UNCHANGED <<resource,dedicated,omitted,pod,svcNS,observed,replaced>>
Next == Create \/ CleanupPod \/ Read \/ Replace \/ Delete
        \/ (phase = "done" /\ UNCHANGED vars)
PodFound == pod # "missed"
ServicePlaced == phase # "create" => svcNS = Workload(resource)
KeepReplacement == replaced => owner = "B"
RemoveOriginal == phase = "done" => owner # "A"
====================================================================
