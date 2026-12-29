// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package crmanager builds controller-runtime Managers for control-plane
// subsystems that need only native leader election (no Manager-owned metrics or
// health servers). The trigger subsystems (kubewatcher, timer, mqtrigger,
// mqt_keda, canaryconfigmgr) use it to run their existing controllers as
// leader-only runnables. Components that also want the Manager's metrics/health
// servers (router, executor, buildermgr) build their Manager inline instead.
package crmanager

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/go-logr/logr"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/fission/fission/pkg/controller"
	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/tenant"
	"github.com/fission/fission/pkg/utils"
)

// NewTriggerManager is the shared bring-up for the trigger subsystems
// (timer/kubewatcher/mqtrigger): resolve the Fission + REST clients, wait for the
// Function CRDs to be served, and build the leader-elected Manager. lockName is the
// per-subsystem Lease name passed to NewLeaderElected. Subsystems do their own
// extra setup (e.g. kubewatcher's Kubernetes client, mqtrigger's queue) and then
// register their reconciler on the returned Manager. Optional hooks run
// after tenant membership changes (see tenant.AddResolverSync).
func NewTriggerManager(ctx context.Context, clientGen crd.ClientGeneratorInterface, lockName string, logger logr.Logger, hooks ...func() bool) (ctrl.Manager, error) {
	fissionClient, err := clientGen.GetFissionClient()
	if err != nil {
		return nil, fmt.Errorf("failed to get fission client: %w", err)
	}
	restConfig, err := clientGen.GetRestConfig()
	if err != nil {
		return nil, fmt.Errorf("failed to get rest config: %w", err)
	}
	if err := crd.WaitForFunctionCRDs(ctx, logger, fissionClient); err != nil {
		return nil, fmt.Errorf("error waiting for CRDs: %w", err)
	}
	return NewLeaderElectedWithContext(ctx, restConfig, lockName, logger, hooks...)
}

// NewLeaderElected builds a Manager whose only job is native leader election.
// Its metrics and health-probe servers are disabled (the subsystem serves its
// own, if any). Leader election is opt-in via LEADER_ELECTION_ENABLED; when
// disabled the Manager runs every runnable unconditionally, preserving
// single-replica behaviour. The lease namespace is auto-detected in-cluster.
// lockName is the Lease name (e.g. "fission-timer") and must be unique per
// subsystem. On losing the lease the Manager stops, so the pod exits and
// rejoins as a standby.
func NewLeaderElected(restConfig *rest.Config, lockName string, logger logr.Logger, hooks ...func() bool) (ctrl.Manager, error) {
	return NewLeaderElectedWithContext(context.Background(), restConfig, lockName, logger, hooks...)
}

// NewLeaderElectedWithContext passes the control plane's name scope to the manager.
func NewLeaderElectedWithContext(ctx context.Context, restConfig *rest.Config, lockName string, logger logr.Logger, hooks ...func() bool) (ctrl.Manager, error) {
	enabled, _ := strconv.ParseBool(os.Getenv("LEADER_ELECTION_ENABLED"))
	mgr, err := controller.NewManager(ctx, restConfig, ctrl.Options{
		Scheme:                        scheme.Scheme,
		Metrics:                       metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress:        "0",
		Cache:                         FissionCacheOptions(),
		LeaderElection:                enabled,
		LeaderElectionID:              lockName,
		LeaderElectionReleaseOnCancel: true,
		Logger:                        logger,
	})
	if err != nil {
		return nil, err
	}
	// Cross-process propagation: under dynamic tenancy every crmanager-based
	// subsystem (the trigger managers — timer/kubewatcher/mqtrigger/canaryconfig)
	// watches Fission CRDs cluster-wide and filters to the live tenant set via
	// MembershipPredicate. Registering the resolver-sync here keeps that set
	// current from the FissionTenant CRs, so a namespace onboarded at runtime
	// reaches each trigger manager without a restart. Read-only — no provisioning;
	// a no-op when dynamic tenancy is off.
	if err := tenant.AddResolverSync(mgr, hooks...); err != nil {
		return nil, err
	}
	return mgr, nil
}

// FissionCacheOptions scopes a Manager's shared cache to exactly the namespaces
// Fission watches (DefaultNSResolver().FissionResourceNS — driven by
// FISSION_DEFAULT_NAMESPACE / FISSION_RESOURCE_NAMESPACES, defaulting to
// "default"). Reconcilers registered on the Manager watch through this cache,
// so scoping it here reproduces the per-namespace informers the subsystems used
// before the controller-runtime migration and keeps RBAC requirements
// unchanged. The cache is inert until a controller registers an informer, so
// this is harmless for Managers that only run non-reconciler runnables.
func FissionCacheOptions() cache.Options {
	if utils.CrdWatchClusterWide() {
		// Cluster-wide cache (dynamic OR cluster mode): Fission-CRD informers see
		// every namespace's CRs so a namespace can be onboarded at runtime without
		// rebuilding the Manager. In dynamic mode reconcilers drop non-tenant
		// objects via controller.MembershipPredicate; in cluster mode every
		// namespace is a tenant. This is the one cluster-wide read the watch design
		// adds, and only over Fission's own CRD types — these CRD-only Managers
		// cache no core/workload type.
		return cache.Options{}
	}
	nsConfig := map[string]cache.Config{}
	for _, ns := range utils.DefaultNSResolver().FissionResourceNamespaces() {
		nsConfig[ns] = cache.Config{}
	}
	return cache.Options{DefaultNamespaces: nsConfig}
}

// LeaderRunnable adapts a leader-only function to a controller-runtime
// Runnable. The Manager invokes it only on the elected leader (or
// unconditionally when leader election is disabled).
type LeaderRunnable func(context.Context) error

func (f LeaderRunnable) Start(ctx context.Context) error { return f(ctx) }

// NeedLeaderElection marks the runnable as leader-only.
func (f LeaderRunnable) NeedLeaderElection() bool { return true }

// NonLeaderRunnable adapts a function to a controller-runtime Runnable that the
// Manager runs on every replica regardless of leadership. Use it for work that
// should also run on standbys, e.g. warming informer caches so failover is
// fast. The Manager starts non-leader runnables before leader-only ones, so a
// cache warmed here is ready by the time a LeaderRunnable consumes it.
type NonLeaderRunnable func(context.Context) error

func (f NonLeaderRunnable) Start(ctx context.Context) error { return f(ctx) }

// NeedLeaderElection marks the runnable as running on every replica.
func (f NonLeaderRunnable) NeedLeaderElection() bool { return false }
