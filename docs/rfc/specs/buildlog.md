# Build log retention

`buildlog` models a builder reply and a Package status update with a budget of three symbols.
A legacy builder sends all output.
The manager can append one symbol before it saves the status.
The model checks both size limits and preservation of short logs and the last builder diagnostic.
The diagnostic guarantee assumes that the extra message fits alongside the diagnostic and truncation notice.
The model excludes JSON encoding and the size of other Package fields.

The implementation retains up to 128 KiB including a notice when earlier output is omitted.
`TestBuildLogTail` checks UTF-8 boundaries and the full pod stream.
`TestPackageStatusBoundsLegacyBuildLog` exercises the status write with an oversized reply.

- `buildlog-sender.cfg` sends an oversized response and violates `SmallReply`.
- `buildlog-legacy.cfg` stores an oversized legacy reply and violates `FitsStatus`.
- `buildlog-head.cfg` loses the final diagnostic and violates `Diagnostic`.
