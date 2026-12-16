-------------------------- MODULE routerretry --------------------------
EXTENDS Naturals, FiniteSets
\* A handler starts on generation 1. Up to two lookups can independently
\* choose index admission or an executor RPC on a refreshed generation.
CONSTANTS OriginalPath, HoldClassic, ReturnAbandoned, UseSnapshot, StopOnCancel
VARIABLES route, path, phase, stream, attempt, held, charged, returned, late
vars == <<route,path,phase,stream,attempt,held,charged,returned,late>>
\* Representative internal and trigger paths. A second rewrite can
\* discard the internal suffix or consume a repeated trigger prefix.
Routes == {"/fission-function/fn/orders", "/api/api/orders", "/api/orders"}
Rewrite(r,p) ==
    IF r = "/fission-function/fn/orders"
    THEN IF p = r THEN "/orders" ELSE "/"
    ELSE CASE p = "/api/api/orders" -> "/api/orders"
           [] p = "/api/orders" -> "/orders"
           [] OTHER -> p
Init ==
    /\ route \in Routes /\ path = route
    /\ phase = "lookup" /\ stream \in BOOLEAN /\ attempt = 0
    /\ held = {} /\ charged = {} /\ returned = {} /\ late = FALSE
Lookup(mode) ==
    /\ phase = "lookup" /\ attempt < 2
    /\ path' = Rewrite(route, IF OriginalPath THEN route ELSE path)
    /\ UNCHANGED route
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
    /\ UNCHANGED <<route,path,stream,attempt,charged,late>>
Resume(cancel) ==
    /\ phase = "backoff"
    /\ phase' = IF cancel /\ StopOnCancel THEN "done" ELSE "lookup"
    /\ late' = (cancel /\ ~StopOnCancel)
    /\ UNCHANGED <<route,path,stream,attempt,held,charged,returned>>
\* An open body or upgraded connection can outlive its response headers
\* in either mode. Only Finish ends the proxy's ownership of that slot.
Headers ==
    /\ phase = "dial" /\ phase' = "drain"
    /\ held' = IF stream \/ HoldClassic THEN held ELSE {}
    /\ returned' = IF stream \/ HoldClassic THEN returned ELSE returned \cup Credit
    /\ UNCHANGED <<route,path,stream,attempt,charged,late>>
Finish ==
    /\ phase \in {"dial","drain","lookup"}
    /\ phase' = "done" /\ held' = {} /\ returned' = returned \cup Credit
    /\ UNCHANGED <<route,path,stream,attempt,charged,late>>
Next == (\E m \in {"rpc","index"} : Lookup(m)) \/ Abandon
        \/ (\E c \in BOOLEAN : Resume(c)) \/ Headers \/ Finish
        \/ (phase = "done" /\ UNCHANGED vars)
StablePath == attempt > 0 => path = Rewrite(route,route)
HeldThroughBody == phase = "drain" => Cardinality(held) = 1
ExactOwner == returned \subseteq charged
NoLeak == Cardinality(held) + Cardinality(returned) = Cardinality(charged)
NoLateLookup == ~late
=========================================================================
