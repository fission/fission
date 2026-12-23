----------------------- MODULE fetchstage -----------------------
(* Two requests miss the same cache entry. The file descriptor of an
   open download continues to refer to the same inode across a rename.
   The first rename wins. No external writer or removal is modeled. *)
EXTENDS Naturals
CONSTANTS Private, Locked, Recheck, Cleanup
VARIABLES phase, staged, lock, winner, visible, dirty
vars == <<phase, staged, lock, winner, visible, dirty>>
Calls == {1, 2}
Inode(i) == IF Private THEN i ELSE 1
Init ==
    /\ phase = [i \in Calls |-> "open"]
    /\ staged = Calls /\ lock = 0 /\ winner = 0 /\ visible = 0 /\ dirty = FALSE

Write(i) ==
    /\ phase[i] = "open"
    /\ phase' = [phase EXCEPT ![i] = "ready"]
    /\ dirty' = (dirty \/ (visible # 0 /\ Inode(i) = Inode(visible)))
    /\ UNCHANGED <<staged, lock, winner, visible>>

Abort(i) ==
    /\ phase[i] \in {"open", "ready"}
    /\ phase' = [phase EXCEPT ![i] = "cleanup"]
    /\ UNCHANGED <<staged, lock, winner, visible, dirty>>

Check(i) ==
    /\ phase[i] = "ready" /\ lock = 0
    /\ LET skip == Recheck /\ visible # 0
       IN /\ phase' = [phase EXCEPT ![i] = IF skip THEN "cleanup" ELSE "publish"]
          /\ lock' = IF Locked /\ ~skip THEN i ELSE 0
    /\ UNCHANGED <<staged, winner, visible, dirty>>

Rename(i) ==
    /\ phase[i] = "publish"
    /\ phase' = [phase EXCEPT ![i] = "cleanup"]
    /\ visible' = i /\ winner' = IF winner = 0 THEN i ELSE winner
    /\ lock' = 0
    /\ UNCHANGED <<staged, dirty>>

Finish(i) ==
    /\ phase[i] = "cleanup"
    /\ phase' = [phase EXCEPT ![i] = "done"]
    /\ staged' = IF Cleanup THEN staged \ {i} ELSE staged
    /\ UNCHANGED <<lock, winner, visible, dirty>>

Next == \E i \in Calls : Write(i) \/ Abort(i) \/ Check(i) \/ Rename(i) \/ Finish(i)
StableBytes == ~dirty
FirstWins == visible = winner
Released == \A i \in Calls : phase[i] = "done" => i \notin staged
Progress == (\A i \in Calls : phase[i] = "done") \/ ENABLED Next
==================================================================
