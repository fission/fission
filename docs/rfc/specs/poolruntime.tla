--------------------------- MODULE poolruntime ---------------------------
(* One exclusive pod with a recorded specialization. Its UID, IP and
   function labels stay constant when kubelet replaces the runtime.
   Container identity is the identity visible at each executor read.
   Stale informer snapshots and EndpointSlice propagation are out of scope. *)
CONSTANTS CheckCache, CheckList, CheckPatch, HonorOverride
(* The status contains the running container ID. A lookup under the
   Environment name misses a renamed runtime without a PodSpec. *)
VARIABLE layout
Recorded == layout # "containerOnly" \/ HonorOverride
VARIABLES runtime, ready, cached, stage, decision, removed
vars == <<layout, runtime, ready, cached, stage, decision, removed>>

Init ==
    /\ layout \in {"default", "containerOnly", "matchingPod"}
    /\ runtime = "loaded" /\ ready = TRUE /\ cached = TRUE
    /\ stage = "idle" /\ decision = "none" /\ removed = FALSE

Replace ==
    /\ ~removed /\ runtime = "loaded"
    /\ runtime' = "generic" /\ ready' = FALSE
    /\ UNCHANGED <<layout, cached, stage, decision, removed>>

Readiness ==
    /\ ~removed /\ ready' = ~ready
    /\ UNCHANGED <<layout, runtime, cached, stage, decision, removed>>

Lookup ==
    /\ ~removed /\ cached /\ ready
    /\ decision' = IF CheckCache /\ Recorded /\ runtime # "loaded" THEN "reject"
                   ELSE IF runtime = "loaded" THEN "serve" ELSE "serveGeneric"
    /\ UNCHANGED <<layout, runtime, ready, cached, stage, removed>>

RestartExecutor ==
    /\ stage = "idle" /\ ~removed
    /\ stage' = "listing" /\ cached' = FALSE
    /\ UNCHANGED <<layout, runtime, ready, decision, removed>>

ListPod ==
    /\ stage = "listing" /\ ~removed
    /\ stage' = IF CheckList /\ Recorded /\ runtime # "loaded" THEN "skip"
                ELSE IF runtime = "loaded" THEN "candidate" ELSE "staleCandidate"
    /\ UNCHANGED <<layout, runtime, ready, cached, decision, removed>>

Claim ==
    /\ stage \in {"candidate", "staleCandidate"} /\ ~removed
    /\ cached' = (~CheckPatch \/ ~Recorded \/ runtime = "loaded")
    /\ stage' = IF ~cached' THEN "skip"
                ELSE IF runtime = "loaded" THEN "adopted" ELSE "adoptedGeneric"
    /\ UNCHANGED <<layout, runtime, ready, decision, removed>>

Cleanup ==
    /\ Recorded /\ runtime = "generic" /\ ~removed
    /\ removed' = TRUE /\ cached' = FALSE
    /\ UNCHANGED <<layout, runtime, ready, stage, decision>>

Next == Replace \/ Readiness \/ Lookup \/ RestartExecutor \/ ListPod \/ Claim \/ Cleanup

NoStaleLookup == decision # "serveGeneric"
NoStaleClaim == stage # "staleCandidate"
NoStaleAdoption == stage # "adoptedGeneric"
KeepLoaded == runtime = "loaded" => (stage # "skip" /\ decision # "reject")
NoResurrection == removed => ~cached
=========================================================================
