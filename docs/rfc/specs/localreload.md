# Local function development

## Plugin discovery

`pluginorder` enumerates all 24 scan orders of four executables.
Two share a filename, a third declares the same plugin under a different filename, and a fourth declares a different plugin.
All four advertise one shared alias.
`Once` checks that discovery probes only one copy of the shared filename.
`Direct` checks that the metadata winner agrees with direct execution.
`Alias` requires the first eligible plugin in search order after resolving name collisions.

The `shadow`, `last` and `early` controls probe a hidden copy, overwrite a matching name and select an alias too early.
The model assumes stable files and successful metadata requests.
The Go tests also cover repeated directories and canceled discovery.

## Local source watches

`localwatch` checks that the last edit reaches the runtime after changes stop.
It models three edits, two new directories and a debounce interval of two ticks.
A pending notification during startup represents an event queued before the CLI starts consuming events.
The model assumes startup finishes, timer ticks progress, file registration succeeds and reloads succeed.
The four faults subscribe late, discard a directory event during debounce, ignore queue overflow or let unrelated files delay a reload.
`localreload` covers failed reloads separately.

## Local function reloads

`localreload` models repeated builds with two temporary directories.
A failed build discards the candidate while the previous runtime continues to serve.
A failed launch allows restoration to succeed or fail before the next edit.
Only a retained running container needs a staging directory on exit.
The `cancel` fault leaves a created container after cancellation during the initial start.
The `bindings` fault keeps Secret and ConfigMap directories on failure when `--keep` is set.
The other four fault cases reuse a live directory, lose cleanup on error, remove the previous version too early or retain files after recovery fails.
The model assumes successful container stop and file removal.
It excludes user-owned directories mounted directly.
