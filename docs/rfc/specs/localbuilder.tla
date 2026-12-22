------------------------ MODULE localbuilder ------------------------
\* Two immutable images. Only A approves the requested custom wrapper.
\* Both accept standard commands. The host always approves the wrapper.
CONSTANT Fault
VARIABLES tag, request, checked, started
Images == {"A", "B"}
Allowed(image) == request = "standard" \/ image = "A"

Init == /\ tag \in Images
        /\ request \in {"standard", "wrapper"}
        /\ checked = "none"
        /\ started = "none"

Retag == /\ tag' \in Images \ {tag}
         /\ UNCHANGED <<request, checked, started>>

Validate == /\ checked = "none"
            /\ checked' = IF request = "standard" THEN "tag"
                          ELSE IF Allowed(tag) \/ Fault = "host" THEN tag
                          ELSE "denied"
            /\ UNCHANGED <<tag, request, started>>

Start == /\ checked \in Images \cup {"tag"}
         /\ started = "none"
         /\ started' = IF checked = "tag" \/ Fault = "tag" THEN tag ELSE checked
         /\ UNCHANGED <<tag, request, checked>>

Next == Retag \/ Validate \/ Start
ImageApproval == started = "none" \/ Allowed(started)
StandardAvailable == request = "standard" => checked # "denied"
=====================================================================
