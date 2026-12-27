--------------------------- MODULE poolruntime ---------------------------
(* One exclusive pod with a recorded specialization. Its UID, IP and
   function labels stay constant when kubelet replaces the runtime.
   Container identity is the identity visible at each executor read.
   Stale informer snapshots and EndpointSlice propagation are out of scope. *)
CONSTANTS CheckCache, CheckList, CheckPatch
VARIABLES runtime, ready, cached, stage, decision, removed
vars == <<runtime, ready, cached, stage, decision, removed>>

Init ==
    /\ runtime = "loaded" /\ ready = TRUE /\ cached = TRUE
    /\ stage = "idle" /\ decision = "none" /\ removed = FALSE

Replace ==
    /\ ~removed /\ runtime = "loaded"
    /\ runtime' = "generic" /\ ready' = FALSE
    /\ UNCHANGED <<cached, stage, decision, removed>>

Readiness ==
    /\ ~removed /\ ready' = ~ready
    /\ UNCHANGED <<runtime, cached, stage, decision, removed>>

Lookup ==
    /\ ~removed /\ cached /\ ready
    /\ decision' = IF CheckCache /\ runtime # "loaded" THEN "reject"
                   ELSE IF runtime = "loaded" THEN "serve" ELSE "serveGeneric"
    /\ UNCHANGED <<runtime, ready, cached, stage, removed>>

RestartExecutor ==
    /\ stage = "idle" /\ ~removed
    /\ stage' = "listing" /\ cached' = FALSE
    /\ UNCHANGED <<runtime, ready, decision, removed>>

ListPod ==
    /\ stage = "listing" /\ ~removed
    /\ stage' = IF CheckList /\ runtime # "loaded" THEN "skip"
                ELSE IF runtime = "loaded" THEN "candidate" ELSE "staleCandidate"
    /\ UNCHANGED <<runtime, ready, cached, decision, removed>>

Claim ==
    /\ stage \in {"candidate", "staleCandidate"} /\ ~removed
    /\ cached' = (~CheckPatch \/ runtime = "loaded")
    /\ stage' = IF ~cached' THEN "skip"
                ELSE IF runtime = "loaded" THEN "adopted" ELSE "adoptedGeneric"
    /\ UNCHANGED <<runtime, ready, decision, removed>>

Cleanup ==
    /\ runtime = "generic" /\ ~removed
    /\ removed' = TRUE /\ cached' = FALSE
    /\ UNCHANGED <<runtime, ready, stage, decision>>

Next == Replace \/ Readiness \/ Lookup \/ RestartExecutor \/ ListPod \/ Claim \/ Cleanup

NoStaleLookup == decision # "serveGeneric"
NoStaleClaim == stage # "staleCandidate"
NoStaleAdoption == stage # "adoptedGeneric"
KeepLoaded == runtime = "loaded" => (stage # "skip" /\ decision # "reject")
NoResurrection == removed => ~cached
=========================================================================
