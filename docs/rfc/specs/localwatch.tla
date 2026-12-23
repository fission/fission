------------------------ MODULE localwatch ------------------------
EXTENDS Naturals
CONSTANT Fault
\* One initial snapshot, up to three later edits and two new subtrees.
\* A pending timer during startup abstracts a queued notification.
VARIABLES starting, revision, served, dirs, watched, timer, quiet
vars == <<starting, revision, served, dirs, watched, timer, quiet>>
Trees == {"first", "second"}

Init == /\ starting = TRUE /\ revision = 0 /\ served = 0
        /\ dirs = {} /\ watched = {} /\ timer = 0 /\ quiet = 0

Ready == /\ starting /\ starting' = FALSE
         /\ UNCHANGED <<revision, served, dirs, watched, timer, quiet>>

\* Each change is either delivered, or lost with an overflow notification.
Change(kind, tree) ==
    LET delivered == ~(starting /\ Fault = "late")
                     /\ ~(kind = "overflow" /\ Fault = "overflow")
                     /\ (kind # "nested" \/ tree \in watched)
    IN /\ revision < 3 /\ revision' = revision + 1
       /\ dirs' = IF kind = "create" THEN dirs \cup {tree} ELSE dirs
       /\ watched' = IF delivered /\ ~(timer > 0 /\ Fault = "drain")
                     THEN dirs' ELSE watched
       /\ timer' = IF delivered THEN 2 ELSE timer
       /\ quiet' = 0
       /\ UNCHANGED <<starting, served>>

\* A sibling file can generate arbitrary noise between quiet ticks.
Noise == /\ timer > 0
         /\ timer' = IF Fault = "noise" THEN 2 ELSE timer
         /\ UNCHANGED <<starting, revision, served, dirs, watched, quiet>>

Tick == /\ ~starting /\ timer > 0
        /\ timer' = timer - 1
        /\ quiet' = quiet + 1
        /\ served' = IF timer = 1 THEN revision ELSE served
        /\ UNCHANGED <<starting, revision, dirs, watched>>

Next == \/ Ready \/ Tick \/ Noise
        \/ Change("file", "root") \/ Change("overflow", "root")
        \/ \E d \in Trees \ dirs : Change("create", d)
        \/ \E d \in dirs : Change("nested", d)

Spec == Init /\ [][Next]_vars /\ WF_vars(Ready) /\ WF_vars(Tick)
Pending == served # revision => timer > 0
Coverage == watched = dirs
QuietDeadline == served # revision => timer + quiet = 2
Converges == <>[](served = revision)
=====================================================================
