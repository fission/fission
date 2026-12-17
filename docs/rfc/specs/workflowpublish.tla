------------------- MODULE workflowpublish -------------------
EXTENDS Naturals
\* A successful run with no Task can finish before its first status.
\* A legacy log may already contain a large inline final document.
CONSTANT Fault
VARIABLES large, stored, result, output, accepted, started, terminal, retry
Init ==
    /\ large \in BOOLEAN /\ stored = FALSE
    /\ result \in (IF large THEN {"none", "legacy"} ELSE {"none"})
    /\ output = "none" /\ accepted = FALSE /\ started = FALSE
    /\ terminal = FALSE /\ retry = FALSE

Spill ==
    /\ large /\ ~stored /\ ~terminal
    /\ stored' = TRUE
    /\ UNCHANGED <<large, result, output, accepted, started, terminal, retry>>

Complete ==
    /\ result = "none" /\ (~large \/ stored \/ Fault = "early")
    /\ result' = IF large THEN "ref" ELSE "inline"
    /\ UNCHANGED <<large, stored, output, accepted, started, terminal, retry>>

Ready == ~terminal /\ result # "none" /\ (result # "legacy" \/ stored \/ Fault = "legacy")
Conflict ==
    /\ Ready /\ ~retry /\ retry' = TRUE
    /\ UNCHANGED <<large, stored, result, output, accepted, started, terminal>>

\* A terminal phase stops future reconciles. A separate condition write
\* can be lost forever if the controller stops immediately after Publish.
Publish ==
    /\ Ready /\ terminal' = TRUE
    /\ output' = IF result = "legacy" THEN (IF stored THEN "ref" ELSE "none") ELSE result
    /\ accepted' = (Fault # "split")
    /\ started' = (Fault # "start")
    /\ UNCHANGED <<large, stored, result, retry>>

Next == Spill \/ Complete \/ Conflict \/ Publish
W40ReadableEvent == result = "ref" => stored
W41AccessibleOutput == terminal => IF large THEN output = "ref" /\ stored ELSE output = "inline"
W42AtomicAcceptance == terminal => accepted
W43Started == terminal => started
==================================================================
