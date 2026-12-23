-------------------------- MODULE routerescape --------------------------
EXTENDS Naturals, Sequences
\* Each decoded prefix byte occupies one literal or three escaped bytes.
\* Offset zero is immediately before the first prefix byte. A suffix
\* contains an encoded slash, so losing RawPath changes the wire path.
CONSTANTS CountEscapes, RestoreRaw
VARIABLES widths, attempt, consumed, offset, rawStart
vars == <<widths,attempt,consumed,offset,rawStart>>
RECURSIVE Size(_)
Size(s) == IF Len(s) = 0 THEN 0 ELSE Head(s) + Size(Tail(s))
Init ==
    /\ widths \in UNION {[1..n -> {1,3}] : n \in 1..4}
    /\ attempt = 1 /\ consumed = 0 /\ offset = 0 /\ rawStart = 0
Advance ==
    /\ consumed < Len(widths)
    /\ consumed' = consumed + 1
    /\ offset' = offset + (IF CountEscapes THEN widths[consumed'] ELSE 1)
    /\ UNCHANGED <<widths,attempt,rawStart>>
Retry ==
    /\ consumed = Len(widths) /\ attempt = 1
    /\ attempt' = 2 /\ consumed' = 0 /\ offset' = 0
    \* With only Path restored, the previous suffix's RawPath no longer
    \* matches it. EscapedPath then falls back to the decoded separators.
    /\ rawStart' = IF RestoreRaw THEN 0 ELSE offset
    /\ UNCHANGED widths
Next == Advance \/ Retry \/ (attempt = 2 /\ consumed = Len(widths) /\ UNCHANGED vars)
ExactBoundary == consumed = Len(widths) => offset = Size(widths)
PreserveEscapes == consumed = Len(widths) => rawStart + offset = Size(widths)
=========================================================================
