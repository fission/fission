------------------------- MODULE aliasdrift -------------------------
(* A status write has resolved the target against generation one. The
   environment and alias informers may observe their updates in either order.
   One in-flight status patch may also race a spec update. *)
CONSTANTS ReadSpec, WatchTarget, GuardPatch
VARIABLES pin, seen, env, queued, drift, stale, wrote
vars == <<pin,seen,env,queued,drift,stale,wrote>>
Init ==
    /\ pin \in {"name","digest"}
    /\ seen = FALSE /\ env = FALSE /\ queued = FALSE /\ drift = FALSE
    /\ stale \in BOOLEAN /\ wrote = FALSE
Environment ==
    /\ ~env
    /\ env' = TRUE
    /\ queued' = (queued \/ seen \/ (pin = "name" /\ ReadSpec))
    /\ UNCHANGED <<pin,seen,drift,stale,wrote>>
Target ==
    /\ ~seen
    /\ seen' = TRUE
    /\ queued' = (queued \/ WatchTarget)
    /\ UNCHANGED <<pin,env,drift,stale,wrote>>
Drain ==
    /\ queued
    /\ drift' = env
    /\ queued' = FALSE
    /\ UNCHANGED <<pin,seen,env,stale,wrote>>
Patch ==
    /\ ~wrote /\ (~stale \/ ~GuardPatch)
    /\ wrote' = TRUE
    /\ UNCHANGED <<pin,seen,env,queued,drift,stale>>
Next == Environment \/ Target \/ Drain \/ Patch
NameMapped == pin = "name" /\ env /\ ~seen => queued \/ drift
Converged == env /\ seen /\ ~queued => drift
CurrentWrite == wrote => ~stale
====================================================================
