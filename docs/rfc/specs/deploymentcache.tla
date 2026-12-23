------------------------- MODULE deploymentcache -------------------------
EXTENDS Naturals

(* Two live generations of one Function share a Service address. A
   snapshot of idle entry A is outstanding at Init. An invalidation
   may remove A before its key is reused by replacement R. The other
   generation B can arrive or leave in either order. Each action is
   serialized by the deployment cache mutex. A request on either generation
   or an address tap refreshes every cached owner. No time elapses
   after the first refresh. *)
CONSTANTS MultiOwner, ScopedRemoval, MatchEntry, RecheckIdle, SharedHits
VARIABLES live, owners, fresh, scanned, removed, touched, evictedFresh
vars == <<live, owners, fresh, scanned, removed, touched, evictedFresh>>
Init ==
    /\ live = {"A"} /\ owners = live /\ fresh = {}
    /\ scanned = FALSE /\ removed = "none" /\ touched = FALSE /\ evictedFresh = FALSE

Publish(x) ==
    /\ x \in {"B", "R"} \ live
    /\ x = "R" => "A" \notin live
    /\ live' = live \cup {x}
    /\ owners' = IF MultiOwner THEN owners \cup {x} ELSE {x}
    /\ UNCHANGED <<fresh, scanned, removed, touched, evictedFresh>>

Remaining(x) == IF ScopedRemoval THEN owners \ {x} ELSE {}
Invalidate(x) ==
    /\ x \in live \cap {"A", "B"}
    /\ live' = live \ {x} /\ owners' = Remaining(x)
    /\ fresh' = fresh \ {x}
    /\ UNCHANGED <<scanned, removed, touched, evictedFresh>>

Refresh(x) ==
    /\ ~touched /\ touched' = TRUE
    /\ x = "tap" \/ x \in live
    /\ fresh' = IF x = "tap" \/ SharedHits THEN owners ELSE {x}
    /\ UNCHANGED <<live, owners, scanned, removed, evictedFresh>>

Evict ==
    /\ ~scanned /\ scanned' = TRUE
    /\ LET keyOwner == IF "A" \in live THEN "A" ELSE "R"
           accept == keyOwner \in live /\ (~MatchEntry \/ keyOwner = "A")
                     /\ (~RecheckIdle \/ keyOwner \notin fresh)
       IN /\ removed' = IF accept THEN keyOwner ELSE "none"
          /\ live' = live \ {removed'}
          /\ owners' = IF accept THEN Remaining(keyOwner) ELSE owners
          /\ fresh' = fresh \ {removed'}
    /\ evictedFresh' = (touched /\ removed' = "A")
    /\ UNCHANGED touched

Next == (\E x \in {"A","B","R"} : Publish(x) \/ Invalidate(x))
        \/ (\E x \in {"tap","A","B","R"} : Refresh(x)) \/ Evict \/ UNCHANGED vars
D1AddressOwners == owners = live
D2KeepReplacement == removed # "R"
D3KeepTouched == ~evictedFresh
=========================================================================
