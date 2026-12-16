---------------------- MODULE specializeretry ----------------------
(* One executor call, at most two fetcher attempts. Startup time is
   abstracted to two ticks and the caller remains live. A connection
   may deliver a POST even when the response is lost. *)
EXTENDS Naturals
CONSTANTS FreshBody, CheckTime, StopConnected, RequireProof, StopRedirect, AllowPreparation
VARIABLES phase, attempt, elapsed, consumed, loads, badBody, late
vars == <<phase, attempt, elapsed, consumed, loads, badBody, late>>
Init ==
    /\ phase = "fetcher" /\ attempt = 1 /\ elapsed = 0
    /\ consumed = FALSE /\ loads = 0 /\ badBody = FALSE /\ late = FALSE

Prepare ==
    /\ phase = "fetcher"
    /\ phase' \in {"dial", "beforeLoad"}
    /\ UNCHANGED <<attempt, elapsed, consumed, loads, badBody, late>>

Refused ==
    /\ phase = "dial" /\ elapsed < 2
    /\ elapsed' \in (elapsed+1)..2
    /\ consumed' = TRUE
    /\ UNCHANGED <<phase, attempt, loads, badBody, late>>

Connect ==
    /\ phase = "dial"
    /\ IF CheckTime /\ elapsed >= 2
       THEN /\ phase' = "done" /\ UNCHANGED <<loads, badBody, late>>
       ELSE /\ phase' = "sent" /\ loads' = loads+1
            /\ badBody' = (consumed /\ ~FreshBody) /\ late' = (elapsed >= 2)
    /\ UNCHANGED <<attempt, elapsed, consumed>>

Response ==
    /\ phase = "sent"
    /\ phase' \in {"done", "ambiguous", "redirect", "connectedError"}
    /\ UNCHANGED <<attempt, elapsed, consumed, loads, badBody, late>>

LocalRetry ==
    /\ phase \in {"redirect", "connectedError"}
    /\ phase' = IF (IF phase = "redirect" THEN StopRedirect ELSE StopConnected)
                THEN "ambiguous" ELSE "dial"
    /\ UNCHANGED <<attempt, elapsed, consumed, loads, badBody, late>>

ExecutorRetry ==
    /\ phase \in {"beforeLoad", "ambiguous"}
    /\ LET retry == attempt < 2 /\ ((phase = "beforeLoad" /\ AllowPreparation) \/ ~RequireProof)
       IN /\ phase' = IF retry THEN "fetcher" ELSE "done"
          /\ attempt' = IF retry THEN attempt+1 ELSE attempt
    /\ elapsed' = 0 /\ consumed' = FALSE
    /\ UNCHANGED <<loads, badBody, late>>

Next == Prepare \/ Refused \/ Connect \/ Response \/ LocalRetry \/ ExecutorRetry
CompleteBody == ~badBody
InBudget == ~late
SingleLoad == loads <= 1
PreparationRetry == phase = "beforeLoad" /\ attempt = 1  => ENABLED (ExecutorRetry /\ phase' = "fetcher")
===================================================================
