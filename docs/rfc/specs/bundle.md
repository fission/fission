# Bundle shutdown and admission delivery

## Bundle startup and shutdown

`bundle` models a service that can start a worker before initialization finishes.
Only a healthy service can wait for a signal.
A job must finish when its entry point returns.
On startup failure the dispatcher cancels the worker before waiting for it.
If the worker fails first, the dispatcher must wake and report failure to Kubernetes.
`TestBundleLifecycle` checks services that block in their entry point and services that return after startup.
`TestServeListenerFailure` checks the worker error path for a required HTTP listener.
`TestRouterListenerFailure` and `TestExecutorListenerFailure` check propagation through the controller manager runnables.
Metrics and profiling listeners are optional and their failures do not cancel the service.
The model assumes a cooperative worker and one failure or signal at a time.
It excludes errors that a subsystem logs without returning.

## Pool slot ownership during address delivery

`addressdelivery` starts after cache admission or successful pod publication.
A local warmup always returns its slot.
An HTTP handler returns its slot on cancellation before the write or when the writer accepts fewer bytes than the address length.
Once the writer accepts the full address, only the router can return that slot.
The model permits another request on the original pod and a replacement at the same address.
`NoLeak` and `NoForeignRelease` compare the active count to the modeled owners.
The model ends at the local handoff.
It excludes failures after the server buffers a full response, remote UnTap delivery and address reuse during remote release.
See `TestAddressDelivery` and `TestAddressDeliveryContext`.

- `addressdelivery-failure.cfg` leaves a failed write charged and violates `NoLeak`.
- `addressdelivery-late.cfg` releases after transfer and violates `NoForeignRelease`.
- `addressdelivery-reuse.cfg` releases by address alone and violates `NoForeignRelease`.

## Expected failures

- `addressdelivery-failure.cfg` leaves a failed write charged and violates `NoLeak`.
- `addressdelivery-late.cfg` releases after transfer and violates `NoForeignRelease`.
- `addressdelivery-reuse.cfg` releases by address alone and violates `NoForeignRelease`.
- `bundle-startup.cfg` waits after startup failure and violates `OnlyHealthyWaits`.
- `bundle-worker.cfg` ignores a failed worker and violates `OnlyHealthyWaits`.
- `bundle-job.cfg` waits for a signal after job completion and violates `OnlyHealthyWaits`.
- `bundle-cancel.cfg` joins a worker before cancellation and violates `CanDrain`.
- `bundle-status.cfg` reports success after worker failure and violates `ExitStatus`.
