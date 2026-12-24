# Archive transfer integrity

## ZIP publication

`zippublish` models one literal source, a similarly named sibling and a previous ZIP.
The writer stages the replacement and checks both ZIP finalization and file close.
A read, write, close or rename failure must preserve the previous ZIP.
The model assumes atomic rename in one directory and successful cleanup.
It excludes process crashes, competing writers and cancellation after the final check.

## Archive downloads

`archivedownload` models a read failure after the HTTP response starts.
The server must abort that response so the client detects truncation.
The client must check the copy, file close and cancellation before publishing.
A competing writer can create the destination at any step before publication.
The model assumes a filesystem with atomic hard links and excludes process crashes.

## Expected failures

- `zippublish-literal.cfg` selects a similarly named file and violates `Exact`.
- `zippublish-stage.cfg` overwrites the existing ZIP before the write completes and violates `Preserved`.
- `zippublish-checkzip.cfg` ignores the final ZIP write error and violates `Finalized`.
- `zippublish-checkfile.cfg` ignores the file close error and violates `Closed`.
- `zippublish-checkcancel.cfg` publishes after observing cancellation and violates `Active`.
- `archivedownload-abortstream.cfg` accepts a truncated HTTP response and violates `Intact`.
- `archivedownload-checkclose.cfg` publishes after a failed file close and violates `Closed`.
- `archivedownload-noreplace.cfg` overwrites a competing writer and violates `Preserved`.
- `archivedownload-checkcancel.cfg` publishes after cancellation and violates `Cancelled`.
