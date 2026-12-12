---------------------------- MODULE tooltenant ----------------------------
(* A tenant has one advertised tool and a queued Function update.
   The resolver may remove the tenant while the worker is publishing.
   Cleanup must run through that worker, and queued work must recheck
   membership at dispatch. No Function delete is assumed. *)
CONSTANTS Sweep, Serialize, CheckMember, FilterDeletion
VARIABLES member, active, visible, work, cleanup
vars == <<member,active,visible,work,cleanup>>
Init ==
    /\ member = TRUE /\ active = TRUE /\ visible = TRUE
    /\ work = "pending" /\ cleanup = FALSE
Read ==
    /\ work = "pending"
    /\ work' = IF member \/ ~CheckMember THEN "publish" ELSE "done"
    /\ UNCHANGED <<member,active,visible,cleanup>>
Publish ==
    /\ work = "publish" /\ work' = "done"
    /\ visible' = TRUE /\ UNCHANGED <<member,active,cleanup>>
Offboard ==
    /\ active /\ active' = FALSE /\ member' = FALSE /\ cleanup' = Sweep
    /\ UNCHANGED <<visible,work>>
Withdraw ==
    /\ cleanup /\ (~Serialize \/ work # "publish")
    /\ visible' = FALSE /\ cleanup' = FALSE
    /\ UNCHANGED <<member,active,work>>
LateFinalizer ==
    /\ ~active /\ ~member /\ ~FilterDeletion
    /\ member' = TRUE /\ UNCHANGED <<active,visible,work,cleanup>>
Done == ~active /\ work = "done" /\ ~cleanup
Next == LateFinalizer \/ Read \/ Publish \/ Offboard \/ Withdraw \/ (Done /\ UNCHANGED vars)
Membership == active = member
Withdrawn == Done => ~visible
Preserve == active => visible
============================================================================
