-------------------------- MODULE workflowspill --------------------------
EXTENDS Naturals

(* Two at-least-once workers compute different large results for the
   same attempt. Each writes to KV before it can append the reference
   to the event log. The log accepts only the first completion. Readers
   replay the winning reference after either worker has made progress.
   Documents are identified by their contents, assuming distinct digests.
   Run deletion and reclamation of unreferenced writes are out of scope. *)
CONSTANT ContentKey
Workers == {1, 2}
Key(w) == IF ContentKey THEN w ELSE 1
VARIABLES kv, phase, winner, ref
vars == <<kv, phase, winner, ref>>

Init ==
    /\ kv = [k \in Workers |-> 0]
    /\ phase = [w \in Workers |-> "compute"]
    /\ winner = 0 /\ ref = 0

Spill(w) ==
    /\ phase[w] = "compute"
    /\ kv' = [kv EXCEPT ![Key(w)] = w]
    /\ phase' = [phase EXCEPT ![w] = "append"]
    /\ UNCHANGED <<winner, ref>>

Append(w) ==
    /\ phase[w] = "append"
    /\ winner' = IF winner = 0 THEN w ELSE winner
    /\ ref' = IF winner = 0 THEN Key(w) ELSE ref
    /\ phase' = [phase EXCEPT ![w] = "done"]
    /\ UNCHANGED kv

Next == (\E w \in Workers : Spill(w) \/ Append(w)) \/ UNCHANGED vars
W11ReplayWinningBytes == winner # 0 => kv[ref] = winner
=========================================================================
