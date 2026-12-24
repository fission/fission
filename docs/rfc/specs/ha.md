# Executor failover

## Executor Service handoff

`executorha` models two healthy replicas and one Lease transfer with a gap between leaders.
`RolloutReady` checks that both replicas can pass their Deployment probe once the leader publishes a route.
`NoStandby` and `AfterSync` restrict publication to a synced leader.
`RouteRepaired` checks that the next successful leader reconciliation repairs drift in the endpoint readiness or Service port.
The model combines both faults into one Boolean and does not bound the time to reconciliation.
`PreserveLeader` checks two races when the outgoing process withdraws its endpoint.
If it reads after the successor publishes, the pod UID prevents removal.
If the successor publishes between read and write, the EndpointSlice resource version prevents removal.

The model covers one address family and abstracts the Kubernetes update as a conditional write.
It assumes accurate leadership observations and excludes network partitions, probe delays and client retries.
An empty Lease or a pending route can interrupt requests.
See `TestExecutorRouteHandoff`, `TestStandbyRejectsExecutorRPCs` and `TestExecutorLeaderElection`.

## Expected failures

- `executorha-readiness.cfg` requires every replica to be leader and violates `RolloutReady`.
- `executorha-leader.cfg` permits a standby to publish and violates `NoStandby`.
- `executorha-sync.cfg` publishes before cache sync and violates `AfterSync`.
- `executorha-owner.cfg` removes another pod's endpoint and violates `PreserveLeader`.
- `executorha-drift.cfg` accepts an unusable endpoint with the expected identity and violates `RouteRepaired`.
- `executorha-version.cfg` applies a stale withdrawal and violates `PreserveLeader`.
