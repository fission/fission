# Kubernetes watch lifetime

`watchlife` models a single subscription with a pending API call, an open stream or a retry delay.
The controller reserves the subscription before opening a stream so tenant removal can cancel a pending call.
Only the dispatch loop closes stream handles, including a handle returned after cancellation.
It closes the failed stream before retrying and keeps outages local to that subscription.

`Owned` counts open handles.
`Scoped` checks that a withdrawn tenant cannot start or retain an uncancelled subscription.
`Isolated` rules out process exit on a reconnect failure.
`Quiescence` requires cancellation to eventually release all handles.
It assumes an API call eventually returns and the dispatch loop can run.
The model excludes resolver lag, resource versions and delivery of events already in flight.

`TestStopDuringRestart` and `TestOffboardDuringOpen` hold the API call open across cancellation.
`TestWatchReconnect` checks cursor handling and retry cancellation.
`TestKubernetesWatchTriggerDynamicTenant` tests removal and replacement in a cluster.
