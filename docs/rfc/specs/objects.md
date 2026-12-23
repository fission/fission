# Executor resource ownership

## Concurrent creation

`createrace` models one worker that finds an object, creates it, or loses a race to create it.
After an `AlreadyExists` response, the worker reads the object again.
If the read fails or the object is terminating, the worker must retry without deleting the object by name.
The same protection applies if a Service adoption update fails after a create conflict.
Only a worker that created a Deployment can request cleanup after a readiness timeout.
An autoscaler must have the requested replica limits and target before the worker returns it.
The model abstracts the other worker into the outcome of the Kubernetes API calls.

## Rollback after failed specialization

`createrollback` starts when a failure requires cleanup.
The worker can own a Service, a Deployment, both or neither.
The autoscaler is the final operation, so a failed step never gives the worker an autoscaler to remove.
The model allows one replacement before deletion and an expired request context.
It assumes the API processes each delete with its UID precondition within the cleanup deadline.
It excludes changes to an object that retains its UID and explicit function deletion.

## Expected failures

- `createrace-trackcreator.cfg` allows the losing worker to remove a Deployment after a timeout and violates `OwnedCleanup`.
- `createrace-recheckwinner.cfg` skips the scale limits check after a create conflict and violates `Bounds`.
- `createrace-rejectdeleting.cfg` accepts a terminating object and violates `Live`.
- `createrace-protectmissing.cfg` permits cleanup after a failed read of the winning object and violates `OwnedCleanup`.
- `createrace-fixtarget.cfg` leaves the autoscaler pointed at the wrong Deployment and violates `Target`.
- `createrollback-record.cfg` schedules deletion of objects the worker did not create and violates `OwnsDeletes`.
- `createrollback-uid.cfg` deletes a replacement by name and violates `PreserveReplacement`.
- `createrollback-context.cfg` reuses an expired context and violates `FinishCleanup`.
- `versionservice-skip.cfg` leaves a retired Service behind and violates `NoLeak`.
- `versionservice-late.cfg` lets an active writer finish after cleanup and violates `NoLeak`.
- `versionservice-reuse.cfg` ignores a recreated version and violates `KeepReplacement`.
- `versionservice-scope.cfg` removes an unrelated Service and violates `KeepOther`.
- `versionservice-debounce.cfg` retains a stale publication record and violates `AllowRepublish`.
