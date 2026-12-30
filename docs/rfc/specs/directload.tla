---------------------------- MODULE directload ----------------------------
(* One direct load, with a local Docker proxy or a pod IP. The proxy can
   accept connections before the server starts. After a POST reaches the
   runtime, losing the response does not imply the load failed. *)
EXTENDS Naturals
CONSTANTS ProbeFirst, RetryProbe, DialOnly, NoRedirect, RequireCompletion
VARIABLES path, phase, tries, loads, outcome, ready, probed
vars == <<path, phase, tries, loads, outcome, ready, probed>>

Init ==
    /\ path \in {"local","pod"}
    /\ phase = IF path = "local" /\ ProbeFirst THEN "probe" ELSE "dial"
    /\ tries = 0 /\ loads = 0 /\ outcome = "none" /\ ready = FALSE /\ probed = FALSE

Probe ==
    /\ phase = "probe"
    /\ \/ /\ phase' = "dial" /\ tries' = 0 /\ probed' = TRUE
       \/ /\ phase' = IF RetryProbe /\ tries = 0 THEN "probe" ELSE "stop"
          /\ tries' = tries+1 /\ UNCHANGED probed
    /\ UNCHANGED <<path, loads, outcome, ready>>

Dial ==
    /\ phase = "dial"
    /\ tries' = tries+1
    /\ \/ /\ phase' = IF tries = 0 THEN "dial" ELSE "stop"
          /\ UNCHANGED loads
       \/ /\ phase' = "sent" /\ loads' = loads+1
    /\ UNCHANGED <<path, outcome, ready, probed>>

Reply ==
    /\ phase = "sent"
    /\ outcome' \in {"lost","redirect","upgrade","node202","complete","error"}
    /\ LET replay == (outcome' = "lost" /\ ~DialOnly)
                   \/ (outcome' = "redirect" /\ ~NoRedirect)
       IN phase' = IF replay /\ tries < 2 THEN "dial" ELSE "stop"
    /\ ready' = (outcome' \in {"complete","node202"} \/
                 (~RequireCompletion /\ outcome' = "upgrade"))
    /\ UNCHANGED <<path, tries, loads, probed>>

Next == Probe \/ Dial \/ Reply
AtMostOneLoad == loads <= 1
Confirmed == ready => outcome \in {"complete","node202"} /\ loads = 1
AcceptSuccess == outcome \in {"complete","node202"} => ready
ProbeBeforeLoad == path = "local" /\ loads > 0 => probed
RecoverProbe == path = "local" /\ phase = "stop" /\ ~probed => tries = 2
=========================================================================
