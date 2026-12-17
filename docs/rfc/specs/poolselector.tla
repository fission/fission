------------------------ MODULE poolselector ------------------------
(* Fixed environment. Each label is a key/value pair. A missing key is
   distinct from equality. A legacy selector can contain a customer
   label and lacks the plain pool's negative image requirement. *)
CONSTANTS Stable, ExcludeImages, PreserveLegacy, ReserveHash
VARIABLES legacy, image, team, original, selector, template
vars == <<legacy, image, team, original, selector, template>>
Images == {"none", "a", "b"}
Teams == {"none", "red", "blue"}
Label(k, v) == IF v = "none" THEN {} ELSE {<<k,v>>}
Identity(i) == {<<"managed","true">>} \cup Label("hash",i)
Select(i,t,old) ==
    [equal |-> Identity(i) \cup (IF old \/ ~Stable THEN Label("team",t) ELSE {}),
     absent |-> ~old /\ ExcludeImages /\ i = "none"]
Matches(s,p) ==
    /\ s.equal \subseteq p
    /\ s.absent => ~\E v \in Images : <<"hash",v>> \in p
Pod(i,t,h) ==
    Identity(IF i # "none" \/ ReserveHash THEN i ELSE h) \cup Label("team",t)
Pending == [equal |-> {}, absent |-> FALSE]
Init ==
    /\ legacy \in BOOLEAN /\ image \in Images /\ team \in Teams
    /\ original = Pending /\ selector = Pending
    /\ template = Pod(image,team,"none")
Create ==
    /\ selector = Pending
    /\ original' = Select(image,team,legacy) /\ selector' = original'
    /\ UNCHANGED <<legacy,image,team,template>>
Edit ==
    /\ selector # Pending /\ UNCHANGED original
    /\ UNCHANGED <<legacy,image>>
    /\ team' \in Teams
    /\ selector' = IF legacy /\ PreserveLegacy THEN selector
                   ELSE Select(image,team',FALSE)
    /\ LET pinned == {p \in selector'.equal : p[1] = "team"}
           value == IF pinned = {} THEN team' ELSE (CHOOSE p \in pinned : TRUE)[2]
       IN \E h \in Images : template' = Pod(image,value,h)
Next == Create \/ Edit
Spec == Init /\ [][Next]_vars
Immutable == selector = original
ValidTemplate == selector # Pending => Matches(selector,template)
Isolated == ~legacy /\ selector # Pending => \A i \in Images \ {image} :
    ~Matches(selector,Pod(i,team,"none"))
Routing == \A i \in Images : (<<"hash",i>> \in template) = (i = image /\ i # "none")
MutableLabels == ~legacy => template = Pod(image,team,"none")
====================================================================
