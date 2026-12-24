# Archive and package updates

## Spec archive selection

`specfiles` checks every subset of three files after glob expansion.
An exclusion can match one file or the parent of another file.
An excluded directory must leave its similarly named sibling intact.
The CLI must reject an empty selection and remove temporary archives when apply returns.
The model assumes a stable directory tree and successful file removal.
It excludes glob parsing, symbolic links and process crashes.

## Saved archive paths

`specpaths` models repeated saves of the same pattern and a subsequent project move.
A sibling directory shares the project name prefix.
Another directory matches the project name if brackets are interpreted as a glob.
The CLI must reject sibling inputs, reuse matching declarations and resolve the saved pattern under the moved project.
The model checks lexical paths and excludes symlinks and concurrent filesystem changes.

## Archive reuse

`archivereuse` checks a local file against one live Package reference.
The object must exist in the configured storage backend, permit shared access and have a matching declared digest.
The model assumes that the storage response is accurate and that the object remains unchanged after lookup.
It does not verify the stored bytes or model failures during upload.

## CLI package updates

`pkgcommand` starts with a CLI snapshot and permits up to two competing writes.
A package update saves the spec and uses the returned generation for the status write.
A rebuild requires a failed package.
A function update checks the original package reference including its resource version.
The model treats these as separate operations.
`CurrentTarget` compares the decision at commit with the current object.
It also checks that unrelated changes can still succeed.
The model excludes deletion, retries after exhaustion and atomicity across resources.

## Expected failures

- `specfiles-honorfiles.cfg` keeps an excluded file and violates `Files`.
- `specfiles-honordirs.cfg` keeps a child of an excluded directory and violates `Trees`.
- `specfiles-requireinput.cfg` packs an empty selection and violates `Input`.
- `specfiles-cleanup.cfg` leaves a temporary archive after apply and violates `Clean`.
- `specpaths-checkparent.cfg` admits a sibling directory with the same prefix and violates `Boundary`.
- `specpaths-relative.cfg` saves an absolute path and violates `Portable`.
- `specpaths-reuse.cfg` creates a second declaration for the same pattern and violates `Unique`.
- `specpaths-literalroot.cfg` expands the project directory as a glob and violates `Correct`.
- `archivereuse-checkscope.cfg` uses a private object for a shared upload and violates `Shared`.
- `archivereuse-checkorigin.cfg` accepts a URL outside the configured storage service and violates `Storage`.
- `archivereuse-checkdigest.cfg` reuses a different digest and violates `Matching`.
- `archivereuse-checkexists.cfg` selects an object that no longer exists and violates `Present`.
- `pkgcommand-owner.cfg` accepts a replacement UID and violates `CurrentTarget`.
- `pkgcommand-generation.cfg` overwrites a changed spec and violates `CurrentTarget`.
- `pkgcommand-failed.cfg` restarts a completed build and violates `CurrentTarget`.
- `pkgcommand-ref.cfg` overwrites a changed function reference and violates `CurrentTarget`.
- `pkgcommand-conflict.cfg` commits a stale read and violates `CurrentTarget`.
