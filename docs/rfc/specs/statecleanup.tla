---------------------- MODULE statecleanup ----------------------
EXTENDS Naturals
\* Two candidate pages, one delayed replica, and the live namespace.
\* A different replica can finish deletion and allow name reuse.
\* A page action records permission to purge at the ownership snapshot.
\* Kubernetes and KV do not provide a cross-store transaction.
CONSTANT Fault
VARIABLES reply, uid, shared, page, approved, unsafe, released, protected
Init == /\ reply = "waiting" /\ uid = 1 /\ shared = FALSE /\ page = 0
        /\ approved = FALSE /\ unsafe = FALSE /\ released = FALSE
        /\ protected = TRUE

Claim ==
    /\ ~shared /\ shared' = TRUE
    /\ UNCHANGED <<reply, uid, page, approved, unsafe, released, protected>>

Replace ==
    /\ uid = 1 /\ uid' = 2
    /\ UNCHANGED <<reply, shared, page, approved, unsafe, released, protected>>

Receive ==
    /\ reply = "waiting" /\ ~released
    /\ reply' \in {"incomplete", IF page = 2 THEN "empty" ELSE "batch"}
    /\ UNCHANGED <<uid, shared, page, approved, unsafe, released, protected>>

Retry ==
    /\ reply = "incomplete" /\ ~released
    /\ reply' = "waiting"
    /\ UNCHANGED <<uid, shared, page, approved, unsafe, released, protected>>

CheckPage ==
    /\ reply = "batch"
    /\ page < 2 /\ ~released
    /\ LET fresh == (uid = 1 \/ Fault = "owner") /\ (~shared \/ Fault = "index")
           allow == IF Fault = "once" /\ page > 0 THEN approved ELSE fresh
       IN /\ reply' = IF allow THEN "waiting" ELSE "skip"
          /\ approved' = allow
          /\ unsafe' = (unsafe \/ (allow /\ (uid # 1 \/ shared)))
          /\ page' = IF allow THEN page + 1 ELSE page
    /\ UNCHANGED <<uid, shared, released, protected>>

Release ==
    /\ (reply \in {"empty", "skip"} \/ (Fault = "missing" /\ reply = "incomplete"))
    /\ ~released /\ released' = TRUE
    /\ protected' = ~(uid = 2 /\ Fault = "release")
    /\ UNCHANGED <<reply, uid, shared, page, approved, unsafe>>

NoPrematureRelease == released => (reply = "skip" \/ (page = 2 /\ reply = "empty"))
Next == Receive \/ Retry \/ Claim \/ Replace \/ CheckPage \/ Release
CurrentOwnerOnly == ~unsafe
KeepReplacementFinalizer == protected
==================================================================
