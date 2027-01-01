// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

/*

This is the Fission Router package.

Its job is to:

  1. Keep track of HTTP triggers and their mappings to functions

     Use the Kubernetes API to get and watch this state.

  2. Given a function, get a reference to a routable function run service

     Use the ContainerPoolManager API to get a service backed by one
     or more function run containers.  The container(s) backing the
     service may be newly created, or they might be reused.  The only
     requirement is that one or more containers backs the service.

  3. Forward the request to the service, and send the response back.

     Plain ol HTTP.

*/

package router

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"golang.org/x/sync/errgroup"
	authorizationv1 "k8s.io/api/authorization/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/cache"
	ctrl "sigs.k8s.io/controller-runtime"
	crcache "sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/source"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	"github.com/fission/fission/pkg/controller"
	"github.com/fission/fission/pkg/crd"
	eclient "github.com/fission/fission/pkg/executor/client"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/mqtrigger/mqpub"
	"github.com/fission/fission/pkg/router/asyncinvoke"
	"github.com/fission/fission/pkg/router/endpointcache"
	"github.com/fission/fission/pkg/statestore"
	"github.com/fission/fission/pkg/svcinfo"
	"github.com/fission/fission/pkg/tenant"
	"github.com/fission/fission/pkg/throttler"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/correlation"
	"github.com/fission/fission/pkg/utils/crmanager"
	"github.com/fission/fission/pkg/utils/httpmux"
	"github.com/fission/fission/pkg/utils/httpsecurity"
	"github.com/fission/fission/pkg/utils/httpserver"
	fissionmetrics "github.com/fission/fission/pkg/utils/metrics"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

// routerScheme is the router Manager's scheme: the Fission CRD types plus the
// Kubernetes built-ins (EndpointSlices for the RFC-0002 endpoint index).
var routerScheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(routerScheme))
	utilruntime.Must(scheme.AddToScheme(routerScheme))
}

// sliceWatchNamespaces returns the namespaces the EndpointSlice informer
// watches: the function namespaces (where the function Services live).
func sliceWatchNamespaces() []string {
	return utils.DefaultNSResolver().FunctionNamespaces()
}

// routerCacheOptions scopes the Manager cache. The trigger/function watches
// stay on the Fission namespaces (crmanager.FissionCacheOptions); when the
// EndpointSlice index is enabled, the slice watch is additionally label-bound
// to Fission-managed slices and scoped to the function namespaces (where the
// function Services live), keeping the informer memory proportional to
// Fission's own objects.
func routerCacheOptions(mode endpointSliceCacheMode) crcache.Options {
	opts := crmanager.FissionCacheOptions()
	ingresses, err := labels.Parse("triggerName,triggerNamespace,functionName")
	utilruntime.Must(err)
	opts.ByObject = map[client.Object]crcache.ByObject{
		&networkingv1.Ingress{}: {Namespaces: map[string]crcache.Config{podNamespace: {}}, Label: ingresses},
	}
	if mode == endpointSliceCacheOff {
		return opts
	}
	sliceByObject := crcache.ByObject{
		Label: labels.SelectorFromSet(labels.Set{fv1.MANAGED_BY_LABEL: fv1.MANAGED_BY_VALUE}),
	}
	// Cluster mode: functions (and their Services) live in any namespace, so the
	// label-bounded slice watch goes cluster-wide (no per-namespace scoping). Other
	// modes scope it to the function namespaces where the Services live.
	if !utils.ClusterTenancyEnabled() {
		sliceNS := map[string]crcache.Config{}
		for _, ns := range sliceWatchNamespaces() {
			sliceNS[ns] = crcache.Config{}
		}
		sliceByObject.Namespaces = sliceNS
	}
	opts.ByObject[&discoveryv1.EndpointSlice{}] = sliceByObject
	return opts
}

// checkSliceWatchRBAC verifies — with an actionable error — that the router
// can list and watch EndpointSlices in every namespace the slice informer
// would watch. Without this preflight a missing Role leaves the manager cache
// retrying a forbidden LIST forever: the router hangs not-ready and the only
// symptom is a reflector error log. The chart renders the required Role +
// RoleBinding (router/role-dataplane.yaml) whenever
// router.endpointSliceCache.mode != off; bespoke-RBAC installs must mirror it.
// On success it returns the exact namespace scopes that passed the review so
// dynamic mode can seed its RBAC cache without repeating the same checks during
// informer setup.
//
// Callers degrade to mode=off on error rather than exiting: the slice cache is
// a warm-path optimization with a full legacy fallback, and crash-looping the
// data plane over a missing optimization grant (e.g. a GitOps prune dropping
// the Role) would turn it into an outage.
func checkSliceWatchRBAC(ctx context.Context, kubeClient kubernetes.Interface) ([]string, error) {
	// Cluster mode watches EndpointSlices cluster-wide, so a single cluster-scoped
	// review (empty Namespace) is the right preflight; other modes check each
	// function namespace the informer scopes to.
	watchNamespaces := sliceWatchNamespaces()
	if utils.ClusterTenancyEnabled() {
		watchNamespaces = []string{""}
	}
	for _, ns := range watchNamespaces {
		if err := checkSliceWatchRBACForNamespace(ctx, kubeClient, ns); err != nil {
			return nil, err
		}
	}
	return watchNamespaces, nil
}

// checkSliceWatchRBACForNamespace verifies list+watch on EndpointSlices in one
// namespace via SelfSubjectAccessReview, returning an actionable error. Used by
// the startup preflight.
func checkSliceWatchRBACForNamespace(ctx context.Context, kubeClient kubernetes.Interface, ns string) error {
	for _, verb := range []string{"list", "watch"} {
		res, err := sliceWatchSAR(ctx, kubeClient, ns, verb)
		if err != nil {
			return fmt.Errorf("error checking endpointslice RBAC in namespace %q: %w", ns, err)
		}
		if !res.Status.Allowed {
			return fmt.Errorf("router is not allowed to %s endpointslices in namespace %q "+
				"(reason: %s); the Helm chart renders the required router-dataplane Role for "+
				"router.endpointSliceCache.mode != off — grant the RBAC to enable the EndpointSlice data plane", verb, ns, res.Status.Reason)
		}
	}
	return nil
}

// sliceWatchAllowedForNamespace reports whether the router may list+watch
// EndpointSlices in one namespace. The dynamic-tenancy resolver-sync hook uses
// it to EXCLUDE explicitly-denied namespaces from the informer set: a namespace
// onboarded at runtime gets its fission-router-dataplane RoleBinding from the
// tenant controller, which races the informer start (issue #3647), and an
// orphaned FissionTenant (namespace deleted) can never pass — either way the
// informer must not wedge readiness on a LIST that only fails. A transient
// apiserver error is reported as allowed (optimistic: the informer's own
// reflector retry handles flakes) so a wobble never tears down working watches.
// The caller (syncInformers) caps this optimism at maxOptimisticSARErrors
// consecutive failures per namespace, after which it excludes the namespace
// regardless of the optimistic allow returned here.
func sliceWatchAllowedForNamespace(ctx context.Context, kubeClient kubernetes.Interface, ns string) (bool, error) {
	for _, verb := range []string{"list", "watch"} {
		res, err := sliceWatchSAR(ctx, kubeClient, ns, verb)
		if err != nil {
			return true, fmt.Errorf("error checking endpointslice RBAC in namespace %q: %w", ns, err)
		}
		if !res.Status.Allowed {
			return false, nil
		}
	}
	return true, nil
}

// sarRetryDelay is the delay between SAR retry attempts in sliceWatchSAR. A
// boot-time apiserver flake must not degrade the data plane for the router's
// whole lifetime, so the SAR is attempted up to 3 times total, waiting this
// delay between attempts, before surfacing the error to the caller.
const sarRetryDelay = 2 * time.Second

// sliceWatchSAR issues one SelfSubjectAccessReview for verb+endpointslices in
// ns, retrying transient apiserver errors (a boot-time flake must not degrade
// the data plane for the router's whole lifetime).
func sliceWatchSAR(ctx context.Context, kubeClient kubernetes.Interface, ns, verb string) (*authorizationv1.SelfSubjectAccessReview, error) {
	sar := &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: ns,
				Verb:      verb,
				Group:     "discovery.k8s.io",
				Resource:  "endpointslices",
			},
		},
	}
	var res *authorizationv1.SelfSubjectAccessReview
	var err error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(sarRetryDelay):
			}
		}
		res, err = kubeClient.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, sar, metav1.CreateOptions{})
		if err == nil {
			break
		}
	}
	return res, err
}

// maxOptimisticSARErrors is the number of consecutive transient SAR failures
// (apiserver flakes, throttling) a namespace is tolerated for before being
// excluded from the informer set. Up to and including this cap the namespace
// stays admitted optimistically — the informer's own reflector retry handles
// transient LIST failures — so a brief wobble never tears down a working
// watch. Exceeding the cap excludes the namespace: a persistently-failing
// check must not wedge /readyz on a LIST that only fails. The counter resets
// on the next successful SAR or when the namespace leaves the live set.
const maxOptimisticSARErrors = 3

// dynamicEndpointCache manages per-namespace EndpointSlice informers in dynamic
// tenancy mode. It re-scopes the informer set as tenants are onboarded/offboarded,
// gating each namespace on a SelfSubjectAccessReview so a namespace whose
// fission-router-dataplane RoleBinding hasn't landed yet is EXCLUDED rather than
// wedging /readyz with a forbidden LIST (issue #3647).
//
// rbacChecked caches namespaces that have passed the SAR. It is pruned on every
// sync for namespaces that have left the live set: offboarding deletes the
// tenant's RoleBinding, so a later re-onboard MUST re-run the SAR rather than
// trust a stale pass — otherwise the informer starts before the binding is
// recreated, its LIST stays forbidden, HasSynced never latches, and /readyz
// returns 503 fleet-wide (no leader election — every replica wedges).
type dynamicEndpointCache struct {
	kubeClient  kubernetes.Interface
	resolver    *utils.NamespaceResolver
	nsInformers *endpointcache.NamespaceInformers
	rbacChecked sync.Map
	logger      logr.Logger
	sarErrors   map[string]int
	mu          sync.Mutex // serializes syncInformers; prevents TOCTOU on namespace set
}

// syncInformers re-scopes the informer set to the resolver's live namespaces,
// filtered by EndpointSlice RBAC. Shared by the startup seed, the post-cache-sync
// re-seed, and the resolver-sync hook so all three apply the same exclusion
// semantics. Returns pending=true when any namespace is still waiting on its
// RBAC — the reconciler requeues until every namespace passes (no tenant event
// fires for a RoleBinding the tenant controller creates asynchronously).
func (d *dynamicEndpointCache) syncInformers(ctx context.Context) (pending bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sarErrors == nil {
		d.sarErrors = make(map[string]int)
	}
	// Re-read inside the lock: the namespace set may have changed since the
	// caller was invoked (startup seed vs. post-cache-sync re-seed vs. hook).
	// Reading after the lock makes last-writer-wins converge — no namespace
	// onboarded during a slow SAR check is silently dropped.
	namespaces := d.resolver.FunctionNamespaces()
	live := make(map[string]struct{}, len(namespaces))
	for _, ns := range namespaces {
		live[ns] = struct{}{}
	}
	// Drop cached passes for namespaces that have left the set:
	// offboarding deletes the tenant's fission-router-dataplane
	// RoleBinding, so a later re-onboard MUST re-run the SAR rather
	// than start an informer whose LIST stays forbidden until the
	// tenant controller recreates the binding — an informer that
	// never syncs holds HasSynced (and so /readyz) false fleet-wide.
	d.rbacChecked.Range(func(k, _ any) bool {
		if _, ok := live[k.(string)]; !ok {
			d.rbacChecked.Delete(k)
		}
		return true
	})
	// Drop stale error counts for namespaces that left the live set.
	for ns := range d.sarErrors {
		if _, ok := live[ns]; !ok {
			delete(d.sarErrors, ns)
		}
	}

	allowed := make([]string, 0, len(namespaces))
	for _, ns := range namespaces {
		if _, ok := d.rbacChecked.Load(ns); ok {
			allowed = append(allowed, ns)
			continue
		}
		ok, err := sliceWatchAllowedForNamespace(ctx, d.kubeClient, ns)
		if err != nil {
			// A cancelled context (router shutting down) surfaces as a SAR
			// error here because sliceWatchSAR returns ctx.Err(). Don't treat
			// that as an apiserver flake: skip the error accounting and log
			// so a shutdown doesn't bump sarErrors and log at Error for every
			// namespace. Both Canceled and DeadlineExceeded are context
			// errors, not genuine API failures. errors.Is rather than
			// ctx.Err()!=nil so a real API failure arriving on a cancelled
			// context (e.g. a test reactor returning assert.AnError) is
			// still counted.
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return pending
			}
			// A transient SAR failure is handled optimistically for up to
			// maxOptimisticSARErrors consecutive attempts; after that the
			// namespace is excluded so a persistently-failing check does not
			// wedge readiness on a LIST that only fails.
			d.sarErrors[ns]++
			pending = true
			if d.sarErrors[ns] <= maxOptimisticSARErrors {
				d.logger.Info("endpointslice RBAC check failed transiently; keeping informer", "namespace", ns)
				allowed = append(allowed, ns)
				continue
			}
			d.logger.Error(err, "endpointslice RBAC check continues to fail; excluding namespace", "namespace", ns, "consecutive_errors", d.sarErrors[ns])
			continue
		}
		delete(d.sarErrors, ns)
		if !ok {
			d.logger.Info("endpointslice RBAC not yet granted for tenant namespace; "+
				"the tenant controller provisions fission-router-dataplane at onboarding — "+
				"namespace excluded from the warm path until it lands", "namespace", ns,
			)
			pending = true
			continue
		}
		d.rbacChecked.Store(ns, struct{}{})
		allowed = append(allowed, ns)
	}
	d.nsInformers.Sync(allowed)
	return pending
}

// setupDynamicEndpointCache wires the dynamic-mode EndpointSlice data plane:
// creates the per-namespace informer manager, seeds the informer set from the
// env config immediately (so HasSynced isn't vacuously true with zero informers),
// and registers a post-cache-sync RunnableFunc that re-seeds from the LIVE
// FissionTenant set. The resolver-sync hook calls Sync on every FissionTenant
// change, so no restart is needed to admit a new tenant's warm path.
//
// The returned InformerSynced gates router readiness: it is true only after
// every running informer has completed its initial LIST. The internal informer
// manager is closed when ctx is cancelled. Successful startup preflight results
// seed rbacChecked so the initial informer sync does not repeat the same
// permission checks. Existing pruning removes those results when a namespace is
// offboarded, so re-onboarding still performs fresh checks.
func setupDynamicEndpointCache(
	ctx context.Context,
	kubeClient kubernetes.Interface,
	index *endpointcache.Index,
	crMgr ctrl.Manager,
	resolverSyncHooks []func() (pending bool),
	logger logr.Logger,
	precheckedSliceNamespaces []string,
) (cache.InformerSynced, []func() (pending bool), error) {
	nsInformers := endpointcache.NewNamespaceInformers(kubeClient, index, logger.WithName("endpointcache"))
	resolver := utils.DefaultNSResolver()
	dynCache := &dynamicEndpointCache{
		kubeClient:  kubeClient,
		resolver:    resolver,
		nsInformers: nsInformers,
		logger:      logger,
	}
	// Reuse successful startup preflight results during initial informer sync.
	for _, ns := range precheckedSliceNamespaces {
		dynCache.rbacChecked.Store(ns, struct{}{})
	}
	// Stop all informers when the router's context is cancelled.
	go func() {
		<-ctx.Done()
		nsInformers.Close()
	}()
	// Seed with the env seed immediately so HasSynced isn't vacuously
	// true with zero informers. The RunnableFunc below re-seeds from
	// the LIVE FissionTenant set after the Manager cache syncs (the
	// direct client list fails before the cache starts).
	dynCache.syncInformers(ctx)
	// After the Manager cache syncs, re-seed the resolver from existing
	// FissionTenant CRs and re-sync the informers to cover tenants that
	// existed before startup. This closes the gap between the env-seed
	// and the live tenant set (the resolver-sync reconciler hasn't run
	// yet — it's registered below and fires on its first Reconcile).
	// Log-and-continue on error: the reconciler retries on the next
	// FissionTenant event, so a transient cache miss isn't fatal.
	if err := crMgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if err := tenant.SyncResolverFromTenants(ctx, crMgr.GetClient(), resolver); err != nil {
			logger.Error(err, "error seeding resolver from existing tenants — reconciler will retry")
			return nil
		}
		dynCache.syncInformers(ctx)
		return nil
	})); err != nil {
		return nil, nil, fmt.Errorf("error registering tenant seed runnable: %w", err)
	}
	resolverSyncHooks = append(resolverSyncHooks, func() (pending bool) {
		return dynCache.syncInformers(ctx)
	})
	// Register the informer-count gauge only after setup has succeeded
	// (crMgr.Add above can fail). Registered here, not inside
	// NewNamespaceInformers, so the constructor stays deterministic per
	// the CLAUDE.md library-constructor guidance.
	endpointcache.RegisterInformersGauge(nsInformers)
	return nsInformers.HasSynced, resolverSyncHooks, nil
}

// runnableFunc adapts a function to a controller-runtime manager.Runnable.
type runnableFunc func(context.Context) error

func (f runnableFunc) Start(ctx context.Context) error { return f(ctx) }

// internalListenerMaxBodyBytes caps the request body size the HMAC
// verifier on the internal listener will buffer. 64 MiB is large enough
// for any realistic JSON / form / small-binary payload that flows from
// timer / kubewatcher / mqtrigger / executor through
// /fission-function/<ns>/<name>, while still bounding the cost of a
// malicious oversized request before the signature check runs. This
// trims significantly below storagesvc's 256 MiB ceiling because
// function-invocation bodies are typically small request payloads, not
// archive uploads.
const internalListenerMaxBodyBytes int64 = 64 << 20

// request url ---[mux]---> Function(name,uid) ----[fmap]----> k8s service url

// request url ---[trigger]---> Function(name, deployment) ----[deployment]----> Function(name, uid) ----[pool mgr]---> k8s service url

// router constructs the public and internal mutable routers and wires
// them to httpTriggerSet's reconciliation loop. Both routers are
// initialised with empty httpmux handlers (everything 404s); the trigger set
// fills them in on first sync. The USE_ENCODED_PATH setting (see issue
// https://github.com/fission/fission/issues/1317) is applied by
// newListenerMuxes on every reconciliation rather than here, so that the
// feature stays on across the atomic mux swaps.
func router(ctx context.Context, logger logr.Logger, mgr *errgroup.Group, httpTriggerSet *HTTPTriggerSet) (*mutableRouter, *mutableRouter, error) {
	publicMR := newMutableRouter(logger, httpmux.New().Handler())
	internalMR := newMutableRouter(logger.WithName("internal"), httpmux.New().Handler())

	err := httpTriggerSet.subscribeRouter(ctx, mgr, publicMR, internalMR)
	if err != nil {
		return nil, nil, err
	}
	return publicMR, internalMR, nil
}

func serve(ctx context.Context, logger logr.Logger, mgr *errgroup.Group, opts Options,
	httpTriggerSet *HTTPTriggerSet,
) error {
	publicMR, internalMR, err := router(ctx, logger, mgr, httpTriggerSet)
	if err != nil {
		return fmt.Errorf("error making router: %w", err)
	}

	// SecurityHeaders wraps the entire public listener so every
	// response — router-owned routes (healthz / version / auth) and
	// user-trigger proxies alike — carries X-Content-Type-Options:
	// nosniff and Vary: Origin. Per-route DenyAllCORS for router-owned
	// routes is wired inside buildMuxes; user-trigger routes do NOT
	// get DenyAllCORS so user functions remain free to emit their own
	// CORS responses (opt-in HTTPTrigger.CorsConfig lands in a follow-up).
	// correlation.Middleware sits inside the OTEL handler so it observes the
	// extracted SpanContext, and honors/mints X-Fission-Request-ID for every
	// request — user-trigger proxies and router-owned routes alike.
	publicHandler := httpsecurity.SecurityHeaders(
		otelUtils.GetHandlerWithOTEL(correlation.Middleware(publicMR), "fission-router", otelUtils.UrlsToIgnore("/router-healthz")),
	)
	mgr.Go(func() error {
		httpserver.Serve(ctx, logger, mgr, httpserver.ServerOptions{
			Name: "router", Addr: strconv.Itoa(opts.Port), Listener: opts.Listener, Handler: publicHandler,
		})
		return nil
	})

	// Internal listener for /fission-function/<ns>/<name>. We wrap the
	// mutable router with the HMAC verifier so an attacker who somehow
	// reaches port 8889 (NetworkPolicy-locked to executor / kubewatcher
	// / timer / mqtrigger) without a valid signature is rejected
	// before reaching the function-handler proxy. An empty
	// FISSION_INTERNAL_AUTH_SECRET is the explicit pass-through mode
	// for first-deploy / migration installs and is safe by virtue of
	// the NetworkPolicy still gating the port.
	master := []byte(os.Getenv("FISSION_INTERNAL_AUTH_SECRET"))
	masterOld := []byte(os.Getenv("FISSION_INTERNAL_AUTH_SECRET_OLD"))
	// correlation.Middleware is wrapped inside both the OTEL handler and the
	// HMAC verifier (added below): the verifier still signs only method + URI +
	// body, so the request-id header it sets post-verification never
	// participates in the signature.
	internalHandlerInner := otelUtils.GetHandlerWithOTEL(correlation.Middleware(internalMR), "fission-router-internal")
	// Use the per-service derived key for ServiceRouterInternal so a
	// leak of the router's runtime memory cannot forge requests on
	// other Fission internal channels (storagesvc, fetcher, builder,
	// executor). See docs/internal-auth/00-design.md.
	verifier := hmacauth.ServiceVerifier(master, masterOld, hmacauth.ServiceRouterInternal, hmacauth.VerifierOpts{
		SkewSec: 60,
		// Cap the request body the verifier will buffer before the
		// signature check; see internalListenerMaxBodyBytes for the
		// rationale behind 64 MiB.
		MaxBodyBytes: internalListenerMaxBodyBytes,
		Logger:       logger.WithName("internal-hmac"),
	})
	// DenyAllCORS wraps the verifier so a browser-driven cross-origin
	// preflight against this listener is rejected with 403 before HMAC
	// even buffers the body. SecurityHeaders is outermost so every
	// response (including 401s from the verifier) carries nosniff and
	// Vary: Origin. The internal listener has no legitimate browser
	// caller — kubewatcher, timer, mqtrigger, canaryconfigmgr, executor,
	// and buildermgr all run pod-to-pod.
	internalHandler := httpsecurity.SecurityHeaders(
		httpsecurity.DenyAllCORS(verifier(internalHandlerInner)),
	)
	mgr.Go(func() error {
		httpserver.Serve(ctx, logger, mgr, httpserver.ServerOptions{
			Name: "router-internal", Addr: strconv.Itoa(opts.InternalPort), Listener: opts.InternalListener, Handler: internalHandler,
		})
		return nil
	})

	return nil
}

// Options configures Start. Each listener is either pre-bound by
// the caller (Listener/InternalListener — e.g. a test harness binding
// 127.0.0.1:0) or bound here from the corresponding port.
type Options struct {
	// Port is the public listener port (user HTTPTriggers, /router-healthz,
	// /_version). Ignored when Listener is set.
	Port int
	// InternalPort is the port for the listener serving
	// /fission-function/<ns>/<name> behind the HMAC verifier
	// (GHSA-3g33-6vg6-27m8 split). Zero or negative values default to
	// svcinfo.PortRouterInternal. Ignored when InternalListener is set.
	InternalPort int
	// Listener optionally pre-binds the public listener.
	Listener net.Listener
	// InternalListener optionally pre-binds the internal listener.
	InternalListener net.Listener
	// Executor is the executor API client used on cache misses.
	Executor eclient.ClientInterface
}

// Start starts a router. The internal listener is mandatory — the public
// listener no longer registers /fission-function/... routes.
func Start(ctx context.Context, clientGen crd.ClientGeneratorInterface, logger logr.Logger, mgr *errgroup.Group, opts Options) error {
	executor := opts.Executor
	if opts.InternalListener == nil && opts.InternalPort <= 0 {
		opts.InternalPort = svcinfo.PortRouterInternal
	}
	// Same-port collision is only possible when both listeners are bound
	// here from ports; pre-bound listeners are distinct by construction.
	if opts.Listener == nil && opts.InternalListener == nil && opts.InternalPort == opts.Port {
		return fmt.Errorf("router internal port (%d) must differ from public port (%d)", opts.InternalPort, opts.Port)
	}
	fmap := makeFunctionServiceMap(logger, time.Minute)

	fissionClient, err := clientGen.GetFissionClient()
	if err != nil {
		return fmt.Errorf("error making the fission client: %w", err)
	}
	kubeClient, err := clientGen.GetKubernetesClient()
	if err != nil {
		return fmt.Errorf("error making the kube client: %w", err)
	}
	restConfig, err := clientGen.GetRestConfig()
	if err != nil {
		return fmt.Errorf("error getting rest config: %w", err)
	}

	err = crd.WaitForFunctionCRDs(ctx, logger, fissionClient)
	if err != nil {
		return fmt.Errorf("error waiting for CRDs: %w", err)
	}

	cfg, err := loadRouterConfig(logger)
	if err != nil {
		return err
	}

	// The slice informer needs read RBAC in the function namespaces (the chart
	// renders it when the mode isn't off). A missing grant would wedge the
	// manager cache sync and hang the router not-ready, so degrade to the
	// legacy data plane loudly instead. Checked before manager construction
	// because the cache options depend on the (possibly downgraded) mode.
	// The pooled proxy transport's effective settings (RFC-0014): the one log
	// line an operator can check to confirm keep-alive / pool sizing took
	// effect (e.g. after using the disableKeepAlive escape hatch).
	effPerHost := cfg.maxIdleConnsPerHost
	if effPerHost <= 0 {
		effPerHost = defaultMaxIdleConnsPerHost
	}
	logger.Info("router proxy transport configured",
		"disableKeepAlive", cfg.disableKeepAlive,
		"maxIdleConnsPerHost", effPerHost,
		"idleConnTimeout", transportIdleConnTimeout)

	requestedMode := cfg.endpointSliceCacheMode
	var precheckedSliceNamespaces []string
	if cfg.endpointSliceCacheMode != endpointSliceCacheOff {
		nsList, rerr := checkSliceWatchRBAC(ctx, kubeClient)
		if rerr != nil {
			logger.Error(rerr, "disabling the EndpointSlice cache (degrading to the executor-RPC data plane)", "requested_mode", cfg.endpointSliceCacheMode)
			cfg.endpointSliceCacheMode = endpointSliceCacheOff
		}
		precheckedSliceNamespaces = nsList
	}
	// Registered unconditionally so the requested-vs-effective mode is
	// alertable: an absent series cannot distinguish "mode=off install" from
	// "RBAC degrade silently turned the data plane off after a restart".
	endpointcache.RegisterModeInfo(string(requestedMode), string(cfg.endpointSliceCacheMode), cfg.endpointSliceEndpointLB)

	// The router runs under a controller-runtime Manager for lifecycle
	// consistency with the rest of the control plane and to host the HTTPTrigger
	// + Function reconcilers. It is stateless and replica-independent, so it
	// uses NO leader election (every replica serves and reconciles its own mux).
	// The Manager owns the metrics server and graceful shutdown; /router-healthz
	// + /readyz stay on the public listener, so the Manager's own health
	// server is disabled.
	var alreadyRegistered prometheus.AlreadyRegisteredError
	if err := ctrlmetrics.Registry.Register(fissionmetrics.Registry); err != nil && !errors.As(err, &alreadyRegistered) {
		logger.Error(err, "failed to register fission metrics collectors")
	}

	metricsBind := httpserver.BindAddrFromEnv("METRICS_ADDR", svcinfo.PortMetrics)

	shutdownTimeout := routerManagerTimeout()
	crMgr, err := controller.NewManager(ctx, restConfig, ctrl.Options{
		GracefulShutdownTimeout: &shutdownTimeout,
		Scheme:                  routerScheme,
		// Scope the shared cache to the Fission-watched namespaces. The
		// reconcilers and the incremental resync read HTTPTriggers + Functions
		// through it, and the router's RBAC is per-namespace Roles (not a ClusterRole) — a
		// cluster-wide cache's list/watch is forbidden, so its sync would time out
		// and the manager would exit. See routerCacheOptions.
		Cache:                  routerCacheOptions(cfg.endpointSliceCacheMode),
		Metrics:                metricsserver.Options{BindAddress: metricsBind},
		HealthProbeBindAddress: "0", // /router-healthz + /readyz stay on the public listener
		LeaderElection:         false,
		Logger:                 logger,
	})
	if err != nil {
		return fmt.Errorf("unable to set up router manager: %w", err)
	}

	triggers, err := makeHTTPTriggerSet(logger.WithName("triggerset"), fmap, fissionClient, kubeClient, crMgr.GetClient(), executor, &tsRoundTripperParams{
		releases:            eclient.ReleasesFor(executor),
		timeout:             cfg.roundTripTimeout,
		timeoutExponent:     cfg.timeoutExponent,
		disableKeepAlive:    cfg.disableKeepAlive,
		keepAliveTime:       cfg.keepAliveTime,
		maxRetries:          cfg.maxRetries,
		svcAddrRetryCount:   cfg.svcAddrRetryCount,
		streamIdleDefault:   cfg.streamIdleDefault,
		maxIdleConnsPerHost: cfg.maxIdleConnsPerHost,
	}, cfg.isDebugEnv, cfg.useEncodedPath, cfg.unTapServiceTimeout, throttler.MakeThrottler(cfg.svcAddrUpdateTimeout))
	if err != nil {
		return fmt.Errorf("error making HTTP trigger set: %w", err)
	}
	// Structured failure-attribution error bodies (RFC-0015). Set on the
	// trigger set (not threaded through the constructor) so every functionHandler
	// it builds inherits it; the escape hatch restores the legacy plain-text body.
	triggers.structuredErrors = cfg.structuredErrors
	triggers.accessLog = cfg.accessLog
	// Incremental route updates (RFC-0013) are the only production path:
	// per-event route-table diffs + handler indirection; muxes rebuild only on
	// shape changes.
	var isTenant func(string) bool
	if utils.CrdWatchClusterWide() {
		isTenant = utils.DefaultNSResolver().IsTenant
	}
	triggers.initIncrementalRoutes(isTenant)

	// resolverSyncHooks collects hooks for the tenant resolver-sync reconciler.
	// The EndpointSlice block below may append one so per-namespace informers
	// re-scope when tenants are onboarded/offboarded at runtime. Passed to
	// AddResolverSync further down. A hook returns pending=true to make the
	// reconciler requeue (no FissionTenant event fires when the missing piece
	// is a RoleBinding provisioned asynchronously by the tenant controller).
	var resolverSyncHooks []func() (pending bool)
	if isTenant != nil {
		resolverSyncHooks = append(resolverSyncHooks, triggers.pruneInactiveRoutes)
	}

	if cfg.endpointSliceCacheMode != endpointSliceCacheOff {
		index := endpointcache.NewIndex()
		endpointcache.RegisterSizeGauge(index)
		executorResolver, ok := triggers.addressResolver.(*executorResolver)
		if !ok {
			return fmt.Errorf("unexpected address resolver type %T", triggers.addressResolver)
		}
		var endpointsSynced cache.InformerSynced
		if utils.DynamicNamespacesEnabled() {
			// Dynamic tenancy: per-namespace informers that re-scope at runtime
			// as tenants are onboarded/offboarded. The manager-cache informer is
			// frozen at startup, so it cannot see EndpointSlices in namespaces
			// added later — this replaces it entirely in dynamic mode. The
			// resolver-sync hook calls Sync on every FissionTenant change, so
			// no restart is needed to admit a new tenant's warm path.
			endpointsSynced, resolverSyncHooks, err = setupDynamicEndpointCache(ctx, kubeClient, index, crMgr, resolverSyncHooks, logger, precheckedSliceNamespaces)
			if err != nil {
				return err
			}
		} else {
			// Static + cluster modes: the manager-cache informer (scoped at
			// startup) covers all watched namespaces — no runtime re-scoping
			// needed. Cluster mode watches cluster-wide; static mode watches
			// the env-seeded set, both fixed for the process lifetime.
			var err error
			endpointsSynced, err = endpointcache.RegisterInformer(ctx, crMgr, index, logger)
			if err != nil {
				return fmt.Errorf("error registering endpointslice informer: %w", err)
			}
		}
		// Gate readiness on the index having seen the initial replay, not just
		// on the Manager's cache being populated: a Ready replica with a
		// partially-filled index serves warm traffic through the executor
		// fallback instead of the fast path — a latency cliff precisely during
		// a rolling upgrade (RFC-0028 §2).
		triggers.endpointsSynced = endpointsSynced
		switch cfg.endpointSliceCacheMode {
		case endpointSliceCacheOn:
			// The client interface carries EnsureCapacity since phase 4; an
			// OLD executor (predating /v2/ensureCapacity) still degrades at
			// runtime via the 404 → legacy-RPC fallback in the resolver.
			triggers.addressResolver = newFallbackResolver(logger, index, executorResolver, executor, cfg.endpointSliceEndpointLB)
		default:
			// Unreachable: loadRouterConfig validates the mode. The guard
			// keeps a future refactor from silently paying for the informer
			// while leaving the legacy resolver wired.
			return fmt.Errorf("unhandled endpointslice cache mode %q", cfg.endpointSliceCacheMode)
		}
		logger.Info("endpointslice cache enabled", "mode", cfg.endpointSliceCacheMode, "endpoint_lb", cfg.endpointSliceEndpointLB,
			"dynamic", utils.DynamicNamespacesEnabled())
	}

	// Build the route providers. The ingress provider is always registered (it
	// serves the deprecated CreateIngress path); the gateway provider is added
	// only when GATEWAY_API_ENABLED is set, so its RBAC is needed only when
	// opted in. A trigger that requests a provider the router did not register
	// gets no route object (and, in a later phase, a status Condition).
	providers, err := buildRouteProviders(logger, kubeClient, restConfig, crMgr.GetCache())
	if err != nil {
		return fmt.Errorf("error building route providers: %w", err)
	}

	// Limit Function updates to the aliases that use their sticky settings.
	if err := crMgr.GetFieldIndexer().IndexField(ctx, &fv1.FunctionAlias{}, aliasFunctionIndex, aliasFunctionNames); err != nil {
		return fmt.Errorf("indexing aliases by Function: %w", err)
	}

	// Register the trigger + function reconcilers. Each signals a debounced mux
	// rebuild. The UID and generation filter drops status-only writes so the
	// router's own HTTPTrigger condition writes don't loop.
	if err := controller.RegisterTenantScopedWithRawSources(crMgr, &fv1.HTTPTrigger{},
		&httpTriggerReconciler{logger: logger.WithName("httptrigger_reconciler"), client: crMgr.GetClient(), ts: triggers, providers: providers},
		"router-httptrigger", 0, []source.Source{ingressSource(crMgr)}, controller.GenerationOrUIDChanged()); err != nil {
		return fmt.Errorf("error registering httptrigger reconciler: %w", err)
	}
	if err := controller.RegisterTenantScopedWithPredicates(crMgr, &fv1.Function{},
		&functionReconciler{logger: logger.WithName("function_reconciler"), client: crMgr.GetClient(), ts: triggers},
		"router-function", 0, controller.GenerationOrUIDChanged()); err != nil {
		return fmt.Errorf("error registering function reconciler: %w", err)
	}

	// RFC-0025: FunctionAlias/FunctionVersion reconcilers, permissive
	// predicates (no default GenerationChangedPredicate — see
	// reconciler_alias.go's doc comment on why a Status-only alias repoint
	// must still fire).
	if err := controller.RegisterTenantScopedWithPredicates(crMgr, &fv1.FunctionAlias{},
		&functionAliasReconciler{logger: logger.WithName("functionalias_reconciler"), client: crMgr.GetClient(), ts: triggers},
		"router-functionalias", 0); err != nil {
		return fmt.Errorf("error registering functionalias reconciler: %w", err)
	}
	if err := controller.RegisterTenantScopedWithPredicates(crMgr, &fv1.FunctionVersion{},
		&functionVersionReconciler{client: crMgr.GetClient(), apiReader: crMgr.GetAPIReader(), ts: triggers},
		"router-functionversion", 0); err != nil {
		return fmt.Errorf("error registering functionversion reconciler: %w", err)
	}

	// Cross-process propagation: under dynamic tenancy, keep the router's resolver
	// in step with the FissionTenant set so a namespace onboarded at runtime is
	// admitted by the tenant-scoped reconcilers above (their MembershipPredicate
	// reads this resolver) and its HTTPTriggers start routing without a restart.
	// The router's cache is already cluster-wide in this mode (FissionCacheOptions).
	// AddResolverSync is a no-op when dynamic tenancy is off.
	if err := tenant.AddResolverSync(crMgr, resolverSyncHooks...); err != nil {
		return fmt.Errorf("error registering tenant resolver-sync: %w", err)
	}

	// RFC-0024 async invocation: open the statestore queue, wire the enqueue
	// branch onto public handlers, and start the per-replica dispatcher. Gated on
	// ASYNC_INVOCATION_ENABLED (the chart sets it only when statestore is on).
	// Open does not dial, so an unreachable statestore does not block startup — an
	// enqueue then 503s (A1) and the dispatcher's leases retry.
	if cfg.asyncInvocationEnabled {
		opened, oerr := statestore.Open(ctx, statestore.Config{Driver: cfg.statestoreDriver, DSN: cfg.statestoreDSN})
		if oerr != nil {
			return fmt.Errorf("async invocation: opening statestore: %w", oerr)
		}
		// Wrap so the async path emits the statestore op metrics and — in external
		// (Postgres-direct) mode, where there is no statestore service to do it —
		// the conservation drift gauge (invariant A5) is observed here. In embedded
		// mode the client driver is not a ConservationReporter, so NewScoped
		// registers no reporter (the statestore service emits it), avoiding double
		// counting.
		caps := statestore.NewScoped(opened, nil)
		defer func() { _ = caps.Close() }()
		queue, qerr := caps.Queue()
		if qerr != nil {
			return fmt.Errorf("async invocation: statestore queue capability: %w", qerr)
		}
		triggers.asyncInvoker = &asyncInvoker{reader: triggers.client, queue: queue, logger: logger.WithName("async_invoker")}

		// Topic destinations publish onto the same store's EventLog (RFC-0027): all
		// current drivers expose every capability, so an EventLog failure here is a
		// store misconfiguration and fails startup exactly like the Queue above.
		eventLog, elerr := caps.EventLog()
		if elerr != nil {
			return fmt.Errorf("async invocation: statestore eventlog capability: %w", elerr)
		}
		// statestore topics append directly; broker topics become durable egress
		// jobs on mq-egress-<type>, executed by that broker head's egress loop —
		// SDKs and credentials never enter the router. The accepted broker types
		// come from the chart (EVENTING_EGRESS_TYPES, set from kafka.enabled): a
		// type is enqueued ONLY when a head exists to drain its queue, because a
		// job on a consumer-less queue never leases, never dead-letters, and is
		// invisible to every DLQ surface — the one loss mode the queue protocol
		// cannot make loud. Unlisted types fail the publish with the unsupported
		// sentinel instead. The publisher's sentinel is translated to the
		// dispatcher's own so the dispatcher can classify without importing mqpub.
		// Lowercased and deduped: MQ types are lowercase tokens, and the value
		// forms queue NAMES — a mis-cased "Kafka" would enqueue to
		// mq-egress-Kafka while the kafka head drains mq-egress-kafka,
		// recreating the exact consumer-less-queue hole this gate closes. A
		// repeated type must also not register the same observable gauge twice.
		egressTypes := slices.Compact(slices.Sorted(slices.Values(
			strings.FieldsFunc(strings.ToLower(os.Getenv("EVENTING_EGRESS_TYPES")),
				func(r rune) bool { return r == ',' || r == ' ' }))))
		egress := mqpub.NewEgressPublisher(queue, egressTypes...)
		topicPublisher := mqpub.NewMultiPublisher(mqpub.NewStatestorePublisher(eventLog), egress)
		for _, t := range egressTypes {
			asyncinvoke.RegisterEgressQueueGauges(queue, t, mqpub.EgressQueueForType(t))
		}
		publishTopic := func(pctx context.Context, ns, mqType, topic, contentType string, payload []byte) error {
			err := topicPublisher.Publish(pctx, ns, mqType, topic, contentType, payload)
			if errors.Is(err, mqpub.ErrUnsupportedMQType) {
				return fmt.Errorf("%w: %w", asyncinvoke.ErrTopicUnsupported, err)
			}
			return err
		}
		// Only direct HTTP publishers wait briefly for retained capacity.
		triggers.asyncInvoker.eventLog = eventLog
		triggers.asyncInvoker.publishTopic = mqpub.NewMultiPublisher(mqpub.NewHTTPStatestorePublisher(eventLog), egress).Publish

		internalURL := svcinfo.NewEnvResolver(svcinfo.FlagValues{}).RouterInternalURL()
		deliverer := asyncinvoke.NewHTTPDelivererWithVersionCheck(internalURL, []byte(os.Getenv("FISSION_INTERNAL_AUTH_SECRET")), nil, logger.WithName("async_deliverer"), versionGone(crMgr.GetAPIReader()))
		// The dispatcher resolves each destination-chain hop's config from the
		// Manager's Function cache (the fv1↔asyncinvoke mapping lives in async.go).
		dispatcher := asyncinvoke.New(asyncinvoke.Options{
			Queue:                 queue,
			Deliverer:             deliverer,
			Logger:                logger.WithName("async_dispatcher"),
			ResolveFunctionConfig: newFunctionConfigResolver(crMgr.GetClient(), logger),
			PublishTopic:          publishTopic,
		})
		if aerr := crMgr.Add(runnableFunc(func(rctx context.Context) error {
			_ = dispatcher.Run(rctx) // returns only on ctx cancellation
			return nil
		})); aerr != nil {
			return fmt.Errorf("async invocation: adding dispatcher runnable: %w", aerr)
		}
		asyncinvoke.RegisterQueueGauges(queue, asyncinvoke.DefaultQueue)
		logger.Info("async invocation enabled", "queue", asyncinvoke.DefaultQueue, "deliveryURL", internalURL, "driver", cfg.statestoreDriver)
	}

	logger.Info("starting router", "port", opts.Port, "internalPort", opts.InternalPort)

	// The public/internal listeners run on an internal GroupManager, hosted by a
	// single Manager runnable.
	err = crMgr.Add(runnableFunc(func(rctx context.Context) error {
		return runListeners(rctx, logger, opts, triggers, crMgr.GetCache().WaitForCacheSync)
	}))
	if err != nil {
		return fmt.Errorf("unable to add router runnable: %w", err)
	}

	return crMgr.Start(ctx)
}

// controller-runtime otherwise returns after 30s even when the HTTP
// listeners have a longer drain. Reserve five seconds for the manager
// to stop its other runnables, without shortening its default timeout.
func routerManagerTimeout() time.Duration {
	const margin = 5 * time.Second
	const longest = time.Duration(1<<63 - 1)
	return max(30*time.Second, min(httpserver.DrainTimeout(), longest-margin)+margin)
}

func runListeners(rctx context.Context, logger logr.Logger, opts Options, triggers *HTTPTriggerSet, waitForSync func(context.Context) bool) error {
	// A failed listener must interrupt cache sync and drain its sibling.
	gm, rctx := errgroup.WithContext(rctx)
	tracer := otel.Tracer("router")
	rctx, span := tracer.Start(rctx, "router/serve")
	defer span.End()
	if err := serve(rctx, logger, gm, opts, triggers); err != nil {
		return err
	}
	// Kick the initial mux build once the cache has synced, so router-owned
	// routes (healthz/version/auth) are installed even with zero triggers.
	// The reconcilers also fire for every existing object; the debouncer
	// coalesces these into a single rebuild.
	if waitForSync(rctx) {
		// Initial table population; idempotent against the reconciler
		// replay that is happening concurrently. The explicit signal
		// covers the zero-object install (router-owned routes must
		// still materialize) and the resync loop is the drift guard.
		if _, err := triggers.resync(rctx, true); err != nil {
			logger.Error(err, "initial route table resync failed; reconciler replay will converge the table")
		}
		triggers.signalMaterialize()
		gm.Go(func() error {
			triggers.resyncLoop(rctx)
			return nil
		})
	}
	<-rctx.Done()
	// The two listener drains run concurrently. Give releases only the
	// remaining HTTP budget, starting the clock before joining handlers.
	drain, cancel := context.WithTimeout(context.WithoutCancel(rctx), httpserver.DrainTimeout())
	defer cancel()
	err := gm.Wait()
	if params := triggers.tsRoundTripperParams; params != nil {
		if waitErr := params.releases.Wait(drain); waitErr != nil {
			logger.Error(waitErr, "router drain expired with upgrades or executor releases outstanding")
		}
	}
	return err
}
