# Package build recovery

## Build files

`buildfiles` checks the names used by the fetcher and builder for Package names up to 253 bytes.
The manager keeps at most 63 bytes and appends a hyphen and a 36-byte UUID.
The temporary sibling models older fetcher images.
`Fits` checks both the temporary file and the deployment name at the old and new length boundaries.
`TestBuildAttemptAPI` exercises the API server with a 253-byte Package name.
A second attempt can stage files before, during or after cleanup.
`Preserved` checks that cleanup leaves those files in place.
`Rejected` checks that invalid requests leave the first attempt intact.
`Clean` checks that successful cleanup removes both source and temporary files.
The model assumes distinct generated UUIDs and successful file operations.
It permits a retry after either removal and makes no guarantee that a client will retry.
`TestBuilder/CleanHandler` checks the HTTP query and `TestDeletePackageFiles` checks the filesystem operations.

## Prebuilt deployment recovery

`prebuilt` models a failed source package that receives a prebuilt deployment through Git or the CLI.
The CLI can also change the environment in the same request.
The package must become ready without a build, unless a later source revision supersedes the deployment.
The model treats a guarded status write as atomic.
It excludes propagation to individual Functions and storage failures.

## Interrupted package rollback

`pkgrollback` checks two Functions, a deployment change, an optional rollback and at most one controller crash.
The rollback has the original content and a new resource version.
A status write can change the resource version without changing content.
The controller records the target before it updates either Function.
It clears the pending state and records the content hash in one status write.
The model checks that partial updates remain recoverable and retries avoid duplicate rollouts.
With weak fairness for controller work, TLC also checks that reconciliation eventually settles.
The model assumes one active reconciler, the current Package CRD and eventual API availability.
It excludes opted-out Functions, concurrent edits to the Functions and source builds.

## Package build results

`buildresult` follows one build from completion to its final Package write.
Success writes the archive and then the status.
Failure writes only the status.
A source or deployment edit, replacement UID, new build request or resumed attempt can occur before either read or commit.
A resumed attempt has the same Package UID, inputs and running status.
The manager compares the attempt ID and generation before each write.
A deployment edit changes generation even when the source hash stays the same.
With an older CRD that drops this field, any change to the running Package resource version requires a fresh reconciliation.
A successful archive write supplies the version for the final status update.
A resource version conflict forces a fresh read.
`CurrentBuild` checks each write separately.
`ChangedInputRetried` and `NoSpuriousRetry` check the choice to requeue.
The model assumes one concurrent change and excludes function updates and external storage.
It does not prove that the next build succeeds.

## Expected failures

- `buildfiles-length.cfg` retains the entire Package name and violates `Fits`.
- `buildfiles-query.cfg` accepts ambiguous cleanup requests and violates `Rejected`.
- `buildfiles-temp.cfg` leaves the fetcher's temporary file and violates `Clean`.
- `buildfiles-reuse.cfg` reuses the source name on a second attempt and violates `Preserved`.
- `prebuilt-recover.cfg` keeps the old failure after a deployment switch and violates `Fetchable`.
- `prebuilt-respectinput.cfg` rebuilds an explicit deployment after an environment edit and violates `NoBuild`.
- `prebuilt-checkrevision.cfg` clears a later source build and violates `Current`.
- `prebuilt-setready.cfg` leaves the readiness condition false and violates `Ready`.
- `pkgrollback-intent.cfg` updates a Function without first recording the pending rollout and violates `Recoverable`.
- `pkgrollback-resume.cfg` skips interrupted work when the rollback restores the old hash and violates `Converged`.
- `pkgrollback-checkstart.cfg` starts a superseded rollout and violates `Current`.
- `pkgrollback-checkfinish.cfg` commits a superseded revision and violates `Current`.
- `pkgrollback-stabletarget.cfg` rolls a Function again after a status-only write and violates `Stable`.
- `buildresult-input.cfg` accepts a changed source and violates `CurrentBuild`.
- `buildresult-generation.cfg` accepts a changed deployment and violates `CurrentBuild`.
- `buildresult-attempt.cfg` accepts a result from a previous running attempt and violates `CurrentBuild`.
- `buildresult-owner.cfg` accepts a replacement or a new build request and violates `CurrentBuild`.
- `buildresult-conflict.cfg` commits a stale read and violates `CurrentBuild`.
- `buildresult-failed.cfg` drops a retry after failure and violates `ChangedInputRetried`.
