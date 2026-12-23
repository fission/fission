# Fetcher restart

`fetchrecovery` models a fetcher restart while the pod volume survives.
The fetcher takes a nonblocking exclusive lock before it writes the directory name into a marker.
After cleanup, the fetcher explicitly unlocks the marker before closing it.
A forked child can otherwise retain the lock until it executes a new program.
After a crash, recovery assumes all descriptors sharing the lock have closed.
`TestFetchRecoveryInheritedMarker` holds a duplicate descriptor across the explicit unlock.
Startup skips live requests and directories without a matching marker.
It checks that the marker in the directory still identifies the locked file before removing payloads.
`Protected` checks that cleanup leaves active, unrelated and replaced payloads alone.
`Recoverable` checks that the marker survives until all temporary payloads are gone.
`Reclaimed` checks that a completed scan removes stale payloads.
`Progress` checks that a scan cannot get stuck before completion.
The model permits another restart between removals.
It assumes successful filesystem operations, cooperating fetchers and a filesystem that supports advisory locks.
It excludes host failure, power loss, empty directories and unmarked files from older images.
A filesystem without supported locks gets normal deferred cleanup only.
`TestFetchRestart` exits a child process during a download and starts a new fetcher on the same volume.
`TestFetchRecoveryOwnership`, `TestFetchRecoveryAfterPartialCleanup` and `TestFetchRecoveryReplacedDirectory` check the file operations at the modeled boundaries.
