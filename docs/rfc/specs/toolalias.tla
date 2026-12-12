----------------------------- MODULE toolalias -----------------------------
(* One registered alias tool from Function A. A new Function can reuse
   the name. A repoint can select an older snapshot without a Tool.
   A temporary miss keeps only a matching previously resolved entry. *)
CONSTANTS CheckOwner, CheckTool, MatchUID, MatchAlias, Withdraw
VARIABLES uid, alias, target, shown, phase
vars == <<uid,alias,target,shown,phase>>
Init ==
    /\ uid = "A" /\ alias = "prod" /\ target = "valid"
    /\ shown = "previous" /\ phase = "initial"
Change ==
    /\ phase = "initial" /\ uid' \in {"A","B"}
    /\ alias' \in {"prod","test"}
    /\ target' \in {"valid","missing","wrongOwner","noTool"}
    /\ phase' = "read" /\ UNCHANGED shown
Reusable == (MatchUID => uid = "A") /\ (MatchAlias => alias = "prod")
Reconcile ==
    /\ phase = "read" /\ phase' = "settled"
    /\ shown' = CASE target = "missing" -> IF Reusable THEN shown ELSE "live"
                    [] target = "noTool" /\ ~CheckTool -> "panic"
                    [] target = "valid" \/ (target = "wrongOwner" /\ ~CheckOwner) -> "snapshot"
                    [] OTHER -> IF Withdraw THEN "absent" ELSE shown
    /\ UNCHANGED <<uid,alias,target>>
Next == Change \/ Reconcile \/ (phase = "settled" /\ UNCHANGED vars)
SafeProjection == shown # "panic"
OwnedSnapshot == shown = "snapshot" => target = "valid"
HideInvalid == phase = "settled" /\ target \in {"noTool","wrongOwner"} => shown # "previous"
SameFunction == uid = "B" /\ phase = "settled" => shown # "previous"
SameAlias == alias = "test" /\ phase = "settled" => shown # "previous"
KeepKnown == phase = "settled" /\ target = "missing" /\ uid = "A" /\ alias = "prod" => shown = "previous"
ShowCurrent == phase = "settled" /\ target = "valid" => shown = "snapshot"
============================================================================
