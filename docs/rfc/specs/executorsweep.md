# Startup cleanup

`executorsweep` starts with two objects from an old executor.
Each object can change once between the list and its deletion.
An update changes the resource version.
A replacement also changes the UID.
The reaper must preserve a changed object and continue to the next object after a conflict.

The model assumes the API accepts each delete with matching preconditions.
It excludes API outages and the later collection of objects skipped on conflict.
`TestCleanupOrphanedConcurrentChange` exercises the shared cleanup loop with Services.
