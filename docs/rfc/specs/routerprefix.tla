-------------------------- MODULE routerprefix --------------------------
EXTENDS Naturals, Sequences
\* Tokens represent decoded path fragments. The mux has already selected
\* the route. A configured prefix without a trailing slash can register
\* both an exact match and a subtree match with one extra separator.
CONSTANTS UseMatch, KeepSeparator
VARIABLES form, kind, tail, keep, phase, sent
vars == <<form,kind,tail,keep,phase,sent>>
Declared == CASE kind = "template" -> "{id}"
              [] kind = "encoded" -> "a%2Fb"
              [] OTHER -> "red"
Value == IF kind = "encoded" THEN "a/b" ELSE "red"
Slash == <<"/">>
Base(v) == <<"/","team","/",v>> \o (IF form = "slash" THEN Slash ELSE <<>>)
Boundary == IF form = "subtree" THEN Slash ELSE <<>>
Request == Base(Value) \o Boundary \o tail
Normalize(s) == IF s = <<>> THEN Slash ELSE IF Head(s) = "/" THEN s ELSE Slash \o s
Init ==
    /\ form \in {"exact","subtree","slash"}
    /\ kind \in {"literal","template","encoded"}
    /\ tail \in {<<>>,<<"item">>,<<"/","item">>}
    /\ form = "exact" => tail = <<>>
    /\ keep \in BOOLEAN /\ phase = "match" /\ sent = <<>>
Forward ==
    /\ phase = "match"
    /\ LET matched == Base(Value) \o Boundary
           trim == IF ~UseMatch THEN Base(Declared)
                   ELSE IF KeepSeparator THEN Base(Value) ELSE matched
           cut == IF keep \/ SubSeq(Request,1,Len(trim)) # trim THEN 0 ELSE Len(trim)
       IN sent' = Normalize(SubSeq(Request,cut+1,Len(Request)))
    /\ phase' = "sent"
    /\ UNCHANGED <<form,kind,tail,keep>>
Next == Forward \/ (phase = "sent" /\ UNCHANGED vars)
CorrectSuffix == phase = "sent" =>
    sent = (IF keep THEN Request ELSE Normalize(Boundary \o tail))
=========================================================================
