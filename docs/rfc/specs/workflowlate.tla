----------------------- MODULE workflowlate -----------------------
EXTENDS Naturals
\* One UID, one shared content hash or checkpoint key. Two workers
\* finish after RunStarted. Cleanup and each worker can interleave.
CONSTANT Fault
VARIABLES phase, trimmed, scanned, listed, present, failed
Workers == {1, 2}
Init == /\ phase = [w \in Workers |-> "write"]
        /\ trimmed = FALSE /\ scanned = FALSE /\ listed = FALSE /\ present = FALSE /\ failed = FALSE

Write(w) ==
    /\ phase[w] = "write"
    /\ present' = TRUE
    /\ phase' = [phase EXCEPT ![w] = IF Fault = "skip" THEN "done" ELSE "check"]
    /\ UNCHANGED <<trimmed, scanned, listed, failed>>

Check(w, error) ==
    /\ phase[w] = "check"
    /\ failed' = (failed \/ error)
    /\ phase' = [phase EXCEPT ![w] =
         IF (IF error THEN Fault = "error" ELSE trimmed) THEN "remove" ELSE "done"]
    /\ UNCHANGED <<trimmed, scanned, listed, present>>

Remove(w) ==
    /\ phase[w] = "remove"
    /\ phase' = [phase EXCEPT ![w] = "done"]
    /\ present' = FALSE
    /\ UNCHANGED <<trimmed, scanned, listed, failed>>

Trim ==
    /\ ~trimmed /\ trimmed' = TRUE
    /\ UNCHANGED <<phase, scanned, listed, present, failed>>

Scan ==
    /\ ~scanned /\ (trimmed \/ Fault = "order")
    /\ scanned' = TRUE /\ listed' = present
    /\ UNCHANGED <<phase, trimmed, present, failed>>

Collect ==
    /\ listed /\ trimmed
    /\ listed' = FALSE /\ present' = FALSE
    /\ UNCHANGED <<phase, trimmed, scanned, failed>>

Next == Trim \/ Scan \/ Collect \/
        (\E w \in Workers : Write(w) \/ Remove(w) \/ (\E e \in BOOLEAN : Check(w, e)))

W29Reclaimed == (trimmed /\ scanned /\ ~listed /\ ~failed /\
                 (\A w \in Workers : phase[w] = "done")) => ~present
W30KeepLive == (~trimmed /\ (\E w \in Workers : phase[w] # "write")) => present
==================================================================
