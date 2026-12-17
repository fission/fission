------------------------- MODULE envdispatch -------------------------
EXTENDS Naturals
(* One namespace/name, initially reconciled at revision 1. The API may
   advance before the cache catches up. A delete and recreate can be
   coalesced into one update. A revision represents both UID and image.
   A handler failure precedes commit. Cleanup here means notification of
   handlers, not successful completion of their Kubernetes operations. *)
CONSTANTS VerifyDelete, PreserveOld, CleanupReplaced, CommitOnSuccess
VARIABLES live, saved, applied, pools, badCleanup, missedImage
vars == <<live, saved, applied, pools, badCleanup, missedImage>>
UID(r) == CASE r = 0 -> "absent" [] r < 3 -> "A" [] OTHER -> "B"
Init ==
    /\ live = 1 /\ saved = 1 /\ applied = 1
    /\ pools = {"A"} /\ badCleanup = FALSE /\ missedImage = FALSE
Change ==
    /\ live' \in CASE live = 1 -> {0,2,3}
                    [] live = 2 -> {0,3}
                    [] live = 0 -> {3}
                    [] OTHER -> {}
    /\ UNCHANGED <<saved, applied, pools, badCleanup, missedImage>>
(* Only an authoritative NotFound is evidence of deletion. *)
Miss(result) ==
    /\ result \in {"error", IF live = 0 THEN "absent" ELSE "present"}
    /\ LET clean == result = "absent" \/ (result = "error" /\ ~VerifyDelete)
       IN /\ saved' = CASE clean -> 0
                          [] ~PreserveOld /\ result = "present" -> live
                          [] OTHER -> saved
          /\ applied' = IF clean THEN 0 ELSE applied
          /\ pools' = IF clean THEN pools \ {UID(saved)} ELSE pools
          /\ badCleanup' = (badCleanup \/ (clean /\ saved # 0 /\ result # "absent"))
    /\ UNCHANGED <<live, missedImage>>
Dispatch(ok) ==
    /\ live # 0
    /\ saved' = IF ok \/ ~CommitOnSuccess THEN live ELSE saved
    /\ applied' = IF ok THEN live ELSE applied
    /\ missedImage' = (missedImage \/
          (ok /\ applied # 0 /\ applied # live /\ saved = live))
    /\ LET retire == ok /\ CleanupReplaced /\ UID(saved) # UID(live)
       IN pools' = IF ok THEN (IF retire THEN pools \ {UID(saved)} ELSE pools)
                               \cup {UID(live)} ELSE pools
    /\ UNCHANGED <<live, badCleanup>>
Next == Change \/ (\E result \in {"error","absent","present"} : Miss(result))
        \/ (\E ok \in BOOLEAN : Dispatch(ok))
ConfirmedDelete == ~badCleanup
LastSuccess == saved = applied
NoLostImage == ~missedImage
NoOrphan == pools = (IF applied = 0 THEN {} ELSE {UID(applied)})
========================================================================
