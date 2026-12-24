# Overlapping archive downloads

`fetchstage` starts after two requests miss the same destination in one fetcher.
Both have an open file descriptor.
A rename changes the visible path and leaves an open writer attached to the same file.
`StableBytes` checks that a late write cannot change an already published file.
`FirstWins` checks that the first publication remains visible.
`Released` checks cleanup on return, including a download or extraction failure.
`Progress` rules out a state with unfinished calls and no possible next step.
The model assumes successful cleanup and excludes process crashes, external volume writers and removal of the published file.
`TestFetchOverlappingDownloads` completes the retry between reads of the original response.
`TestConcurrentFetchPublication` races eight publishers.
`TestFetchStagingCleanup`, `TestFetchChecksumFailure` and `TestFetchOCIPublishFailure` check the volume after real file operations.
