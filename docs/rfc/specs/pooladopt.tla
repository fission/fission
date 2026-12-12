---------------------------- MODULE pooladopt ----------------------------
EXTENDS Naturals, FiniteSets

(* Two specialized pods with distinct addresses share a function generation.
   A completed adoption stamps the pod and publishes it before readiness.
   A late adoption can overlap live requests after the startup timeout.
   Each pod has one request slot. A stamp shields it from orphan cleanup.
   Only the pool index is visible to both admission and the idle reaper.
   Model a zero retention floor. Ignore pods deleted during startup. *)
CONSTANTS PoolIndex, PreserveActive, CheckBeforeStamp, ChargeRequest
Pods == {"a", "b"}
VARIABLES claimed, indexed, busy, serving, rejected
vars == <<claimed, indexed, busy, serving, rejected>>

Init == /\ claimed = {} /\ indexed = {} /\ busy = {}
        /\ serving = {} /\ rejected = {}

Adopt(p) ==
    /\ p \notin claimed \cup rejected
    /\ claimed' = claimed \cup {p}
    /\ indexed' = IF PoolIndex THEN indexed \cup {p} ELSE indexed
    /\ busy' = IF ChargeRequest THEN busy \cup {p}
               ELSE IF PreserveActive THEN busy ELSE busy \ {p}
    /\ UNCHANGED <<serving, rejected>>

(* A pre-label pod whose function cannot be resolved has no usable key. *)
Reject(p) ==
    /\ p \notin claimed \cup rejected \cup indexed
    /\ rejected' = rejected \cup {p}
    /\ claimed' = IF CheckBeforeStamp THEN claimed ELSE claimed \cup {p}
    /\ UNCHANGED <<indexed, busy, serving>>

(* A concurrent cold start can publish before the adoption pass reaches p. *)
Publish(p) ==
    /\ p \notin indexed \cup rejected \cup claimed
    /\ indexed' = indexed \cup {p}
    /\ busy' = busy \cup {p}
    /\ serving' = serving \cup {p}
    /\ UNCHANGED <<claimed, rejected>>

Serve(p) ==
    /\ p \in indexed \ busy
    /\ busy' = busy \cup {p}
    /\ serving' = serving \cup {p}
    /\ UNCHANGED <<claimed, indexed, rejected>>

Release(p) ==
    /\ p \in serving
    /\ busy' = busy \ {p}
    /\ serving' = serving \ {p}
    /\ UNCHANGED <<claimed, indexed, rejected>>

Next == \/ \E p \in Pods : Adopt(p) \/ Reject(p) \/ Publish(p) \/ Serve(p) \/ Release(p)
        \/ UNCHANGED vars

D1ClaimedPodsReachable == claimed \subseteq indexed
D2NoFalseIdle == serving \subseteq busy
D3NoPhantomRequest == busy \subseteq serving
=========================================================================
