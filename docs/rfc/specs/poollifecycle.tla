------------------------- MODULE poollifecycle -------------------------
EXTENDS Naturals
(* A single Environment name. Revision 0 is absent, 1 is enabled,
   2 disables the pool, 3 is a new UID, 4 updates the original runtime.
   Reconciliation installs a snapshot and synchronizes the pools.
   A caller can retain an older snapshot during package resolution.
   A warm image pool can exist before the plain pool is reconciled. *)
CONSTANTS CheckSize, RefreshCache, ValidateRequest, SyncImages
VARIABLES current, cached, plain, image, request, served, ready
vars == <<current,cached,plain,image,request,served,ready>>
Enabled(r) == r \in {1,3,4}
Init ==
    /\ current \in {1,2} /\ cached = current
    /\ plain = 0 /\ image \in {0,current}
    /\ request = 0 /\ served = FALSE /\ ready = FALSE
Reconcile(r) ==
    /\ r \in CASE current \in {1,2,4} -> {0,1,2,3,4}
                 [] current = 0 -> {0,3}
                 [] OTHER -> {0,3}
    /\ current' = r /\ ready' = TRUE
    /\ cached' = IF RefreshCache THEN r ELSE cached
    /\ plain' = IF r = 2 /\ ~CheckSize /\ plain = 0 THEN r
                ELSE IF Enabled(r) THEN r ELSE 0
    /\ image' = IF ~Enabled(r) \/ image = 0 \/ (image # 3 /\ r = 3) THEN 0
                ELSE IF plain = 0 /\ ~SyncImages THEN image ELSE r
    /\ UNCHANGED <<request,served>>
Lookup ==
    /\ ready /\ request = 0 /\ cached # 0
    /\ request' = cached /\ UNCHANGED <<current,cached,plain,image,served,ready>>
Acquire ==
    /\ request # 0 /\ request' = 0
    /\ LET accepted == (~ValidateRequest \/ request = current)
                       /\ (~CheckSize \/ Enabled(request))
       IN /\ served' = (served \/ (accepted /\ request # current))
          /\ image' = IF accepted THEN request ELSE image
    /\ UNCHANGED <<current,cached,plain,ready>>
Next == (\E r \in 0..4 : Reconcile(r)) \/ Lookup \/ Acquire
CurrentCache == ready => cached = current
NoDisabledPool == ready /\ ~Enabled(current) => plain = 0 /\ image = 0
NoStaleRequest == ~served
OnlyCurrentImage == ready /\ image # 0 => image = current
========================================================================
