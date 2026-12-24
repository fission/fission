# Tenant membership under delayed callbacks

`tenantrefresh` follows one dynamic namespace through deletion or termination with a pending finalizer.
A delayed onboarding callback and two full refreshes can overlap.
Each writer reads the same informer cache and publishes its result before the next writer reads.
An onboarding callback checks the current tenant before adding its namespace.
Once all notifications finish, the resolver must exclude the removed tenant.
The model assumes successful reads and excludes static seeds, duplicate declarations and re-enrollment.
`TestDelayedTenantCreate` also checks UID replacement.
`TestTenantRefreshOrder` checks overlapping writers and preservation of the last snapshot on error.
`TestResolverSyncPredicate` and `TestResolverSkipsTerminatingTenant` check termination without a generation change.

- `tenantrefresh-order.cfg` publishes an older cache read last and violates `Converged`.
- `tenantrefresh-callback.cfg` trusts an old onboarding notification and violates `Converged`.
- `tenantrefresh-termination.cfg` counts a terminating tenant and violates `Converged`.
- `tenantrefresh-notify.cfg` misses the termination event and violates `Converged`.
