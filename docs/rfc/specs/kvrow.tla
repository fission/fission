------------------------- MODULE kvrow -------------------------
EXTENDS Naturals
\* A transaction holds an existing row or an uncommitted insert.
\* A waiter sees either the old state after rollback, or version 1
\* expiring at tick 1 after commit. Each successful write gets one tick.
CONSTANT Early
VARIABLES initial, op, now, phase, expiry, result, deadline
vars == <<initial,op,now,phase,expiry,result,deadline>>
Init ==
    /\ initial \in {"existing","insert"}
    /\ op \in {"overwrite","create","update","delete"}
    /\ now = 0 /\ phase = "blocked"
    /\ expiry = IF initial = "existing" THEN 3 ELSE 0
    /\ result = "pending" /\ deadline = 0
Wait ==
    /\ phase = "blocked" /\ now < 2
    /\ now' = now + 1
    /\ UNCHANGED <<initial,op,phase,expiry,result,deadline>>
Release(commit) ==
    /\ phase = "blocked" /\ phase' = "locked"
    /\ expiry' = IF commit THEN 1 ELSE expiry
    /\ UNCHANGED <<initial,op,now,result,deadline>>
Apply ==
    /\ phase = "locked" /\ phase' = "done"
    /\ LET at == IF Early = initial THEN 0 ELSE now
           live == at < expiry
           conflict == IF op = "create" THEN live
                       ELSE op \in {"update","delete"} /\ ~live
       IN /\ result' = CASE conflict -> "conflict"
                         [] op = "delete" -> "deleted"
                         [] live -> "version2"
                         [] OTHER -> "version1"
          /\ deadline' = IF conflict \/ op = "delete" THEN 0 ELSE at + 1
    /\ UNCHANGED <<initial,op,now,expiry>>
Next == Wait \/ (\E c \in BOOLEAN : Release(c)) \/ Apply
        \/ (phase = "done" /\ UNCHANGED vars)
Expired == (phase = "done" /\ now >= expiry) =>
    result = (IF op \in {"delete","update"} THEN "conflict" ELSE "version1")
Live == (phase = "done" /\ now < expiry) =>
    result = (CASE op = "create" -> "conflict"
                [] op = "delete" -> "deleted"
                [] OTHER -> "version2")
FreshTTL == result \in {"version1","version2"} => deadline = now + 1
====================================================================
