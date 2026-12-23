# Archive storage and cleanup

## Archive listing during concurrent deletion

`archivelist` models directory enumeration followed by two metadata reads.
One archive may disappear before or after its metadata read.
The response must still include the stable archive when storage is available.
A missing storage directory or a permission error must produce an HTTP error.
The model permits a deleted entry to appear if the walker already read its metadata.
It excludes failures while writing the HTTP response.

## Local archive publication

`archiveput` models writing a temporary file, validation, close, cancellation and rename.
The storage service checks the upload size.
The model also checks cancellation and client digest verification.
The local upload path in this change checks size and close errors.
It does not yet check request cancellation or verify a digest.
The destination may already contain a completed archive.
Until publication, readers must see the previous state and temporary files must stay private.
Failures must remove the temporary file without replacing the destination.
The model assumes same-directory atomic rename and successful cleanup.
It excludes process crashes, power loss and S3 uploads.

## Archive cleanup

`archiveprune` checks one candidate during a storage scan.
The pruner skips recent uploads and reads Package references after the scan.
It checks for cancellation before deletion and uses one goroutine for both operations.
The model checks that an old orphan is removed when the scan finishes without cancellation.
It excludes references added after the Package read and cancellation during a backend delete.

`prunescope` checks a scoped or legacy archive in two namespaces.
Dynamic and cluster modes must read both namespaces before deletion.
Static mode must preserve scoped archives outside its configured set.
The model assumes legacy references in static mode belong to configured namespaces.
A failed list must stop deletion in every mode.

`archiveref` checks all pairs of source and deployment references for one old object.
A storage service ID or a direct S3 URL for that bucket and key keeps the archive.
An unrelated bucket or key must not prevent removal.
The model uses URL categories.
The Go tests check parsing, endpoint matching and escaping.

`s3scan` models two pages of old objects, including two unreferenced archives.
The scan must exclude sibling directories, folder markers and unrelated keys.
A failed or cancelled scan must leave every object intact.
The model assumes the configured prefix is reserved for Fission archive names.
It does not model rollback of a delete already accepted by S3.

- `archivelist-skipmissingentry.cfg` aborts the listing on a concurrent delete and violates `KeepStable`.
- `archivelist-preserverooterror.cfg` treats a missing storage directory as empty and violates `SurfaceFailure`.
- `archivelist-reportfailure.cfg` returns an empty HTTP 200 on a storage error and violates `ValidResponse`.
- `archiveput-stage.cfg` exposes a partial archive and violates `Atomic`.
- `archiveput-hidestaging.cfg` exposes an internal filename and violates `Private`.
- `archiveput-checksize.cfg` publishes an incomplete upload and violates `Complete`.
- `archiveput-checkcancel.cfg` publishes a cancelled upload and violates `Complete`.
- `archiveput-checkdigest.cfg` publishes a file with a mismatched checksum and violates `Complete`.
- `archiveput-checkclose.cfg` ignores a close error and violates `Complete`.
- `archiveput-cleanfailure.cfg` leaks a temporary file after an error and violates `Clean`.
- `archiveprune-checkcancel.cfg` deletes after cancellation and violates `Stop`.
- `archiveprune-readafterscan.cfg` misses a reference added during the scan and violates `KeepReferenced`.
- `archiveprune-respectage.cfg` deletes a recent upload and violates `KeepRecent`.
- `archiveprune-serialdelete.cfg` sends to a closed queue and violates `NoPanic`.
- `prunescope-wideread.cfg` omits a late tenant and violates `CompleteRead`.
- `prunescope-requiresuccess.cfg` deletes after a failed list and violates `FailClosed`.
- `prunescope-checkowner.cfg` deletes outside the static namespace set and violates `KnownOwner`.
- `archiveref-readsource.cfg` ignores a source reference and violates `Preserve`.
- `archiveref-readdeployment.cfg` ignores a deployment reference and violates `Preserve`.
- `archiveref-readpath.cfg` misses direct S3 links and violates `Preserve`.
- `archiveref-matchbucket.cfg` keeps an orphan because another bucket has the same key and violates `RemoveOrphan`.
- `s3scan-delimit.cfg` includes a sibling prefix and violates `Directory`.
- `s3scan-validatekey.cfg` treats other objects as archives and violates `ArchiveOnly`.
- `s3scan-requirecomplete.cfg` uses a partial result after an error and violates `Complete`.
- `s3scan-cancelio.cfg` leaves a scan running after cancellation and violates `Stop`.
