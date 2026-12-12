// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package mcp implements the fission-bundle --mcpPort subsystem: a Model Context
// Protocol (MCP) server that exposes opted-in Functions as tools. It watches
// Function CRDs, advertises those whose Tool is set over the MCP Streamable HTTP
// transport, and proxies tools/call to the router internal listener with the
// existing ServiceRouterInternal HMAC signing. It is read-only against the
// cluster (plus best-effort status conditions) and adds no new data path.
package mcp

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"golang.org/x/sync/errgroup"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/controller"
	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/router/streaming"
	storagesvcClient "github.com/fission/fission/pkg/storagesvc/client"
	"github.com/fission/fission/pkg/tenant"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/crmanager"
	"github.com/fission/fission/pkg/utils/httpserver"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

// envAllowInsecure, when "true", permits the MCP server to start without a
// signing key (every caller gets a wildcard scope). Without it, an empty
// JWT_SIGNING_KEY is a hard startup error so the endpoint fails closed rather
// than silently serving every tool unauthenticated.
const envAllowInsecure = "MCP_ALLOW_INSECURE"

// Start runs the MCP server subsystem. It builds a non-leader-elected,
// namespace-scoped cache manager over Functions (every replica serves the full
// tool list, so reconcile must run on each), registers the tool reconciler, and
// serves the MCP endpoint on port until ctx is cancelled.
//
// Options configures Start. The listener is either pre-bound by the caller
// (Listener — e.g. a test harness binding 127.0.0.1:0) or bound here from
// Port.
type Options struct {
	// Port is the MCP server port. Ignored when Listener is set.
	Port int
	// Listener optionally pre-binds the listener.
	Listener net.Listener
	// RouterInternalURL is the resolved ROUTER_INTERNAL_URL passed down from
	// fission-bundle (the same value kubewatcher/timer/mqt receive), so
	// library constructors stay deterministic for unit tests.
	RouterInternalURL string
}

func Start(ctx context.Context, clientGen crd.ClientGeneratorInterface, logger logr.Logger,
	mgr *errgroup.Group, opts Options) error {
	routerInternalURL := opts.RouterInternalURL
	logger = logger.WithName("mcp")

	fissionClient, err := clientGen.GetFissionClient()
	if err != nil {
		return fmt.Errorf("failed to get fission client: %w", err)
	}
	restConfig, err := clientGen.GetRestConfig()
	if err != nil {
		return fmt.Errorf("failed to get rest config: %w", err)
	}
	if err := crd.WaitForFunctionCRDs(ctx, logger, fissionClient); err != nil {
		return fmt.Errorf("error waiting for CRDs: %w", err)
	}

	// Read secrets here (not in library constructors) per the deterministic
	// constructor convention. An empty signing key puts authz in dev pass-through
	// mode; an empty HMAC master leaves outbound calls unsigned.
	authz := NewAuthorizer([]byte(os.Getenv("JWT_SIGNING_KEY")))

	// Fail closed: refuse to serve unauthenticated unless explicitly opted in.
	// Pass-through grants every caller a wildcard scope and can invoke any
	// Tool-exposed function via the internal listener, so it must be a deliberate
	// choice, not the consequence of a missing key.
	allowInsecure, _ := strconv.ParseBool(os.Getenv(envAllowInsecure))
	if !authz.Enabled() && !allowInsecure {
		return fmt.Errorf("refusing to start MCP server without authentication: set JWT_SIGNING_KEY to scope agent access, or %s=true to explicitly run the endpoint unauthenticated (dev only)", envAllowInsecure)
	}

	// Honor the same cluster-wide streaming idle-timeout override the router
	// applies to IdleTimeoutSeconds=0 functions (pkg/router/config.go), with
	// the shared validation — a function must get one idle policy regardless
	// of whether it is invoked via HTTPTrigger or tools/call. Unset (zero)
	// keeps the fv1.DefaultStreamIdleSeconds package default.
	var streamIdleDefault time.Duration
	if v := os.Getenv("ROUTER_STREAM_IDLE_TIMEOUT"); v != "" {
		d, perr := streaming.ParseIdleTimeout("ROUTER_STREAM_IDLE_TIMEOUT", v)
		if perr != nil {
			return perr
		}
		streamIdleDefault = d
	}
	proxy := NewProxy(routerInternalURL, storagesvcClient.HMACSecretFromEnv(), logger, streamIdleDefault)
	registry := NewRegistry()
	server := NewServer(registry, proxy, authz, logger)

	// No leader election: each replica maintains its own in-memory registry and
	// serves tools/list from it, so each must run the reconciler. The cache is
	// scoped to the Fission-watched namespaces (per-namespace RBAC Roles forbid a
	// cluster-wide watch), mirroring the router manager.
	crMgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme:                 scheme.Scheme,
		Cache:                  crmanager.FissionCacheOptions(),
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		LeaderElection:         false,
		Logger:                 logger,
	})
	if err != nil {
		return fmt.Errorf("unable to set up mcp manager: %w", err)
	}

	r := &FunctionToolReconciler{
		logger: logger.WithName("function_tool_reconciler"),
		client: crMgr.GetClient(),
		reg:    registry,
		server: server,
	}
	// Both watches feed one worker. Even different Functions can compete for
	// a tool name, so registry changes and SDK publication must stay ordered.
	changes := make(chan event.GenericEvent, 1)
	if utils.CrdWatchClusterWide() {
		r.isTenant = utils.DefaultNSResolver().IsTenant
		// Enqueue cleanup after resolver updates. An empty key cannot identify
		// a Function. Retry a busy channel via the resolver's hook backoff.
		if err := tenant.AddResolverSync(crMgr, func() bool {
			select {
			case changes <- event.GenericEvent{Object: &fv1.Function{}}:
				return false
			default:
				return true
			}
		}); err != nil {
			return fmt.Errorf("registering MCP tenant sync: %w", err)
		}
	}
	sources := []source.TypedSource[reconcile.Request]{
		source.Channel(changes, &handler.EnqueueRequestForObject{}),
		// Sources start before the worker. Use the same deduplicating queue for
		// names released by the worker, without blocking it on a channel send.
		source.Func(func(_ context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
			r.enqueue = q.Add
			return nil
		}),
	}
	if err := controller.RegisterTenantScopedWithRawSources(crMgr, &fv1.Function{}, r, "mcp-function", 1, sources, controller.GenerationOrUIDChanged()); err != nil {
		return fmt.Errorf("error registering mcp function reconciler: %w", err)
	}

	// RFC-0025: re-reconcile a Tool-bearing Function's entry when the
	// FunctionAlias it targets repoints. Permissive predicates -- see
	// FunctionAliasToolReconciler's doc comment on why the default
	// GenerationChangedPredicate would drop every resolver repoint.
	aliasR := &FunctionAliasToolReconciler{
		client:  crMgr.GetClient(),
		changes: changes,
	}
	if err := controller.RegisterTenantScopedWithPredicates(crMgr, &fv1.FunctionAlias{}, aliasR, "mcp-functionalias", 0); err != nil {
		return fmt.Errorf("error registering mcp functionalias reconciler: %w", err)
	}

	// ready flips true once the Function cache has synced (the manager starts
	// added runnables only after cache sync), so a replica reports ready only
	// after its registry is being populated. Without this an agent that connects
	// during warm-up gets an empty tools/list as a *successful* response (a silent
	// wrong answer it won't retry). /healthz stays liveness-only.
	var ready atomic.Bool
	if err := crMgr.Add(manager.RunnableFunc(func(rctx context.Context) error {
		ready.Store(true)
		logger.Info("mcp function cache synced; serving tools")
		<-rctx.Done()
		return nil
	})); err != nil {
		return fmt.Errorf("adding mcp readiness runnable: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if ready.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	// Server spans on the /mcp mount only -- NOT the whole mux (/healthz and
	// /readyz stay unspanned, kubelet-probe-noise-free, by simply never being
	// wrapped, no filter list needed). otel wraps OUTSIDE authz.HTTPMiddleware
	// (already inside server.HTTPHandler()), matching the router-public
	// precedent (otelUtils.GetHandlerWithOTEL wraps outside the
	// per-route auth wrapper so an unauthenticated 401/403 still gets a
	// span). No filter is needed here: the MCP transport has no
	// infinite-lifetime SSE route -- streaming tool calls ride the POST
	// request's own SSE response (progress notifications), which completes
	// when the buffered CallToolResult returns, so its server span has the
	// same bounded lifetime as any other POST /mcp request.
	mux.Handle("/mcp", otelUtils.GetHandlerWithOTEL(server.HTTPHandler(), "fission-mcp"))
	mgr.Go(func() error {
		httpserver.Serve(ctx, logger, mgr, httpserver.ServerOptions{
			Name: "mcp", Addr: strconv.Itoa(opts.Port), Listener: opts.Listener, Handler: mux,
		})
		return nil
	})

	if authz.Enabled() {
		logger.Info("starting mcp server", "port", opts.Port, "authEnabled", true)
	} else {
		// Pass-through mode grants every caller a wildcard scope. Explicitly
		// opted in via MCP_ALLOW_INSECURE; loud so it is never mistaken for a
		// scoped deployment.
		logger.Info("WARNING: starting mcp server with authentication DISABLED — every caller can list and invoke all tools (set JWT_SIGNING_KEY to scope access)", "port", opts.Port)
	}
	return crMgr.Start(ctx)
}
