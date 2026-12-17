------------------------- MODULE pluginorder -------------------------
EXTENDS Sequences, Naturals
\* Two executables named foo, a renamed copy declaring foo, and another
\* plugin. All advertise one shared alias. Scan order is PATH order.
CONSTANT Fault
Exact == {"first", "second"}
Files == Exact \cup {"renamed", "other"}
VARIABLES order, probes, winner, alias
vars == <<order, probes, winner, alias>>
Items(s) == {s[i] : i \in DOMAIN s}
Init ==
    /\ order = <<>> /\ probes = <<>>
    /\ winner = "none" /\ alias = "none"

Scan(f) ==
    /\ f \notin Items(order)
    /\ order' = Append(order, f)
    /\ LET shadow == f \in Exact /\ Items(order) \cap Exact # {}
           run == ~shadow \/ Fault = "shadow"
           prefer == winner = "none" \/ f \in Exact \/ Fault = "last"
       IN /\ probes' = IF run THEN Append(probes, f) ELSE probes
          /\ winner' = IF run /\ prefer /\ f # "other" THEN f ELSE winner
    /\ UNCHANGED alias

Resolve ==
    /\ Items(order) = Files /\ alias = "none"
    /\ LET eligible == IF Fault = "early" THEN Files ELSE {winner,"other"}
       IN alias' = Head(SelectSeq(probes, LAMBDA f : f \in eligible))
    /\ UNCHANGED <<order, probes, winner>>

Next == (\E f \in Files : Scan(f)) \/ Resolve
Once == Len(SelectSeq(probes, LAMBDA f : f \in Exact)) <= 1
Direct == Items(order) \cap Exact # {} =>
          winner = Head(SelectSeq(order, LAMBDA f : f \in Exact))
Alias == alias # "none" =>
         alias = Head(SelectSeq(order, LAMBDA f : f \in (Exact \cup {"other"})))
=====================================================================
