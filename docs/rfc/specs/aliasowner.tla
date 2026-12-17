---------------------------- MODULE aliasowner ----------------------------
(* Version 9 belongs to A. Version 1 belongs to B. They share one digest.
   The Function can disappear or be replaced without a version event.
   Only a positive resolution asserts the status target is current. *)
CONSTANTS WatchFunction, CheckName, CheckDigest
VARIABLES live, pin, chosen, resolved, phase
vars == <<live,pin,chosen,resolved,phase>>
Owner == [v \in {1,9} |-> IF v = 9 THEN "A" ELSE "B"]
Init ==
    /\ live = "A" /\ pin \in {"digest","name"}
    /\ chosen = 9 /\ resolved = TRUE /\ phase = "start"
Change ==
    /\ phase = "start" /\ live' \in {"B","absent"}
    /\ phase' = IF WatchFunction THEN "pending" ELSE "done"
    /\ UNCHANGED <<pin,chosen,resolved>>
Eligible(v) == live # "absent" /\
    IF pin = "name" THEN v = 9 /\ (CheckName => Owner[v] = live)
                    ELSE CheckDigest => Owner[v] = live
Resolve ==
    /\ phase = "pending" /\ phase' = "done"
    /\ resolved' = (Eligible(9) \/ Eligible(1))
    /\ chosen' = IF Eligible(9) THEN 9 ELSE IF Eligible(1) THEN 1 ELSE chosen
    /\ UNCHANGED <<live,pin>>
Next == Change \/ Resolve \/ (phase = "done" /\ UNCHANGED vars)
Owned == phase = "done" /\ resolved => Owner[chosen] = live
Rediscover == phase = "done" /\ live = "B" /\ pin = "digest" => resolved /\ chosen = 1
Preserve == ~resolved => chosen = 9
============================================================================
