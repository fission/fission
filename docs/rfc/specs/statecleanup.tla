---------------------- MODULE statecleanup ----------------------
EXTENDS Naturals
\* Two candidate pages, one delayed replica, and the live namespace.
\* A different replica can finish deletion and allow name reuse.
\* A page action records permission to purge at the ownership snapshot.
\* Kubernetes and KV do not provide a cross-store transaction.
CONSTANT Fault
VARIABLES uid, shared, page, approved, unsafe, released, protected
Init == /\ uid = 1 /\ shared = FALSE /\ page = 0
        /\ approved = FALSE /\ unsafe = FALSE /\ released = FALSE
        /\ protected = TRUE

Claim ==
    /\ ~shared /\ shared' = TRUE
    /\ UNCHANGED <<uid, page, approved, unsafe, released, protected>>

Replace ==
    /\ uid = 1 /\ uid' = 2
    /\ UNCHANGED <<shared, page, approved, unsafe, released, protected>>

CheckPage ==
    /\ page < 2 /\ ~released
    /\ LET fresh == (uid = 1 \/ Fault = "owner") /\ (~shared \/ Fault = "index")
           allow == IF Fault = "once" /\ page > 0 THEN approved ELSE fresh
       IN /\ approved' = allow
          /\ unsafe' = (unsafe \/ (allow /\ (uid # 1 \/ shared)))
          /\ page' = IF allow THEN page + 1 ELSE 2
    /\ UNCHANGED <<uid, shared, released, protected>>

Release ==
    /\ page = 2 /\ ~released /\ released' = TRUE
    /\ protected' = ~(uid = 2 /\ Fault = "release")
    /\ UNCHANGED <<uid, shared, page, approved, unsafe>>

Next == Claim \/ Replace \/ CheckPage \/ Release
CurrentOwnerOnly == ~unsafe
KeepReplacementFinalizer == protected
==================================================================
