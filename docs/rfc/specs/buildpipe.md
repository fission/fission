# Build command output

`buildpipe` models a command that writes two stderr chunks before its final stdout chunk.
One chunk fills the pipe.
The parent drains a shared pipe and waits for the command before returning.
`CanFinish` checks that the command can make progress without external cancellation.
`Joined` checks that the parent has waited and drained all written chunks on return.
`Stopped` checks cancellation, which the model treats as an immediate process exit.
The model excludes descendants that leave the process group, I/O errors and a blocked pod log sink.
`TestBuildOutput` exercises the real pipes.
`TestCancelBuildProcessGroup` checks that cancellation also closes the child's output.

- `buildpipe-serial.cfg` waits for stdout before reading stderr and violates `CanFinish`.
- `buildpipe-line.cfg` abandons a long line and violates `Joined`.
- `buildpipe-cancel.cfg` leaves the command running and violates `Stopped`.
- `buildpipe-wait.cfg` returns without waiting and violates `Joined`.
