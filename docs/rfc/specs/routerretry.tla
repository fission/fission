-------------------------- MODULE routerretry --------------------------
EXTENDS Naturals, FiniteSets
\* A handler starts on generation 1. Up to two lookups can independently
\* choose index admission or an executor RPC on a refreshed generation.
CONSTANTS HoldClassic, ReturnAbandoned, UseSnapshot, StopOnCancel
VARIABLES phase, stream, attempt, held, charged, returned, late
vars == <<phase,stream,attempt,held,charged,returned,late>>
Init ==
    /\ phase = "lookup" /\ stream \in BOOLEAN /\ attempt = 0
    /\ held = {} /\ charged = {} /\ returned = {} /\ late = FALSE
Lookup(mode) ==
    /\ phase = "lookup" /\ attempt < 2
    /\ attempt' = attempt + 1
    /\ held' = {<<mode, attempt', IF mode = "rpc" THEN attempt' + 1 ELSE 1>>}
    /\ charged' = charged \cup held'
    /\ phase' = "dial" /\ UNCHANGED <<stream,returned,late>>
Credit == {<<x[1],x[2],IF UseSnapshot THEN x[3] ELSE 1>> : x \in held}
Abandon ==
    /\ phase = "dial" /\ attempt = 1
    /\ phase' = "backoff" /\ held' = {}
    /\ returned' = IF stream /\ ~ReturnAbandoned /\ (\E x \in held : x[1] = "rpc")
                   THEN returned ELSE returned \cup Credit
    /\ UNCHANGED <<stream,attempt,charged,late>>
Resume(cancel) ==
    /\ phase = "backoff"
    /\ phase' = IF cancel /\ StopOnCancel THEN "done" ELSE "lookup"
    /\ late' = (cancel /\ ~StopOnCancel)
    /\ UNCHANGED <<stream,attempt,held,charged,returned>>
\* An open body or upgraded connection can outlive its response headers
\* in either mode. Only Finish ends the proxy's ownership of that slot.
Headers ==
    /\ phase = "dial" /\ phase' = "drain"
    /\ held' = IF stream \/ HoldClassic THEN held ELSE {}
    /\ returned' = IF stream \/ HoldClassic THEN returned ELSE returned \cup Credit
    /\ UNCHANGED <<stream,attempt,charged,late>>
Finish ==
    /\ phase \in {"dial","drain","lookup"}
    /\ phase' = "done" /\ held' = {} /\ returned' = returned \cup Credit
    /\ UNCHANGED <<stream,attempt,charged,late>>
Next == (\E m \in {"rpc","index"} : Lookup(m)) \/ Abandon
        \/ (\E c \in BOOLEAN : Resume(c)) \/ Headers \/ Finish
        \/ (phase = "done" /\ UNCHANGED vars)
HeldThroughBody == phase = "drain" => Cardinality(held) = 1
ExactOwner == returned \subseteq charged
NoLeak == Cardinality(held) + Cardinality(returned) = Cardinality(charged)
NoLateLookup == ~late
=========================================================================
