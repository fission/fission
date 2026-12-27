// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	k8sTypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	k8sCache "k8s.io/client-go/tools/cache"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/go-logr/logr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/cache"
	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/executor/executortype"
	"github.com/fission/fission/pkg/executor/fscache"
	"github.com/fission/fission/pkg/executor/metrics"
	"github.com/fission/fission/pkg/executor/reaper"
	"github.com/fission/fission/pkg/executor/reaper/idle"
	executorUtils "github.com/fission/fission/pkg/executor/util"
	fetcherConfig "github.com/fission/fission/pkg/fetcher/config"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/utils"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

var (
	_ executortype.ExecutorType = &GenericPoolManager{}
)

type requestType int

const (
	GET_POOL requestType = iota
	CLEANUP_POOL
	GET_ENV_POOLS
	REAP_IDLE_POOLS
	TRACK_IMAGE_POOL
)

type (
	GenericPoolManager struct {
		logger logr.Logger

		// pools is keyed by poolKey(env UID, image hash): the env UID alone
		// for plain fetcher-based pools, or env UID + "/" + image hash for
		// per-image image-volume pools (RFC-0001 Path B).
		pools map[string]*GenericPool
		// The actor tracks adopted Deployments until the first request
		// supplies the OCI package spec needed to build a GenericPool.
		unattachedImages map[k8sTypes.UID]imageDeployment
		kubernetesClient kubernetes.Interface
		metricsClient    metricsclient.Interface
		nsResolver       *utils.NamespaceResolver

		fissionClient versioned.Interface
		envCacheMu    sync.RWMutex // serialize reconciliation against in-flight cache fills
		functionEnv   *cache.Cache[client.ObjectKey, *fv1.Environment]
		fsCache       *fscache.FunctionServiceCache
		instanceID    string
		// Startup runs adoption and cleanup serially for each executor type.
		serviceAdoptionAttempted bool
		requestChannel           chan *request

		// crClient is the executor Manager's cache-backed client, used by
		// getFunctionEnv to resolve a function's Environment and by the pool /
		// reconcilers to read pods (replacing poolpodcontroller's and the per-pool
		// informer listers). Set in RegisterReconcilers.
		crClient client.Client

		// readyPodQueues maps pool key (poolKey(env UID, image hash)) -> a
		// pool's readyPodQueue, published by the actor on pool create and
		// removed on destroy. The Pod reconciler reads it lock-free
		// (sync.Map) to feed warm pods into the right pool's queue.
		readyPodQueues sync.Map

		// imageVolumeOK is the once-evaluated RFC-0001 Path B gate:
		// ENABLE_OCI_IMAGE_VOLUME opted in AND the cluster supports
		// KEP-4639 image volumes (>= 1.33).
		imageVolumeOK bool

		enableIstio   bool
		fetcherConfig *fetcherConfig.Config

		defaultIdlePodReapTime time.Duration
		// ociPoolIdleReapTime is the idle window after which an empty
		// per-image pool deployment is reaped (RFC-0012; OCI_POOL_IDLE_REAP_TIME).
		ociPoolIdleReapTime time.Duration

		poolPodC *PoolPodController

		podSpecPatch               *apiv1.PodSpec
		objectReaperIntervalSecond time.Duration

		// podReadyTimeout bounds how long choosePod waits for a warm pod; parsed
		// once from POD_READY_TIMEOUT and handed to every pool.
		podReadyTimeout time.Duration

		// maxPendingSpecializations bounds specializations in flight per
		// function on the ensureCapacity path (0 disables); parsed once from
		// EXECUTOR_MAX_PENDING_SPECIALIZATIONS_PER_FUNCTION. See ReserveCapacity.
		maxPendingSpecializations int

		// functionServicesEnabled is the RFC-0002 gate (ENABLE_FUNCTION_SERVICES):
		// when on, every invoked poolmgr function gets a headless selector
		// Service so the EndpointSlice controller publishes its specialized
		// pods to the router's slice-fed index. Disabled in Istio mode, whose
		// functions are addressed via Istio services instead.
		functionServicesEnabled bool

		// fnSvcEnsured holds one *fnSvcAttempt per (Function UID, version).
		// A generation change bypasses the debounce window immediately.
		fnSvcEnsured sync.Map
		// Serialize background writes with deletion for the same UID. A
		// fixed set of locks bounds memory as Functions come and go.
		fnSvcLocks      [256]sync.Mutex
		versionSvcLocks [256]sync.Mutex

		// provisioner maintains warm specialized pods for functions opted
		// into ProvisionedConcurrency (RFC-0026). nil if the feature is
		// disabled (no env var config — see Step 9). Set in
		// RegisterReconcilers after crClient is available.
		provisioner *Provisioner

		// retainedFn reports whether a live FunctionAlias still references a
		// (function UID, generation) pin (RFC-0025 versionretain.View.Retained),
		// forwarded to the idle reaper's PoolDeleteStrategy so it can exempt
		// that generation from the "drain everything but the latest" rule. Set
		// once via SetVersionRetain, from start.go, after the view is
		// constructed; nil (never set — e.g. in tests) keeps the pre-RFC-0025
		// behaviour.
		retainedFn func(uid k8sTypes.UID, gen int64) bool
	}
	request struct {
		requestType
		ctx       context.Context
		env       *fv1.Environment
		image     *imageDeployment // TRACK_IMAGE_POOL only
		verifyEnv bool             // a function lookup can race reconciliation
		// oci selects a per-image image-volume pool (RFC-0001 Path B),
		// including its pod-spec variant (RFC-0012 B-fetcher);
		// nil selects the env's plain fetcher-based pool.
		oci             *ociPoolSpec
		responseChannel chan *response
	}
	response struct {
		error
		pool    *GenericPool
		created bool
		// pools is the GET_ENV_POOLS payload: every live pool of an env
		// (plain + per-image).
		pools []*GenericPool
	}
)

func MakeGenericPoolManager(ctx context.Context,
	logger logr.Logger,
	fissionClient versioned.Interface,
	kubernetesClient kubernetes.Interface,
	metricsClient metricsclient.Interface,
	fetcherConfig *fetcherConfig.Config,
	instanceID string,
	podSpecPatch *apiv1.PodSpec,
) (executortype.ExecutorType, error) {

	gpmLogger := logger.WithName("generic_pool_manager")

	enableIstio := false
	if len(os.Getenv("ENABLE_ISTIO")) > 0 {
		istio, err := strconv.ParseBool(os.Getenv("ENABLE_ISTIO"))
		if err != nil {
			gpmLogger.Error(err, "failed to parse 'ENABLE_ISTIO', set to false")
		}
		enableIstio = istio
	}

	// RFC-0001 Path B gate, evaluated once (shared helper, so poolmgr and
	// newdeploy cannot drift).
	imageVolumeOK := executorUtils.ImageVolumeGate(gpmLogger, kubernetesClient.Discovery())

	poolPodC := NewPoolPodController(gpmLogger, kubernetesClient)
	gpm := &GenericPoolManager{
		logger:                     gpmLogger,
		pools:                      make(map[string]*GenericPool),
		imageVolumeOK:              imageVolumeOK,
		kubernetesClient:           kubernetesClient,
		nsResolver:                 utils.DefaultNSResolver(),
		metricsClient:              metricsClient,
		fissionClient:              fissionClient,
		functionEnv:                cache.MakeCache[client.ObjectKey, *fv1.Environment](10*time.Second, 0),
		fsCache:                    fscache.MakeFunctionServiceCache(gpmLogger),
		instanceID:                 instanceID,
		requestChannel:             make(chan *request),
		defaultIdlePodReapTime:     2 * time.Minute,
		ociPoolIdleReapTime:        ociPoolIdleReapTimeFromEnv(logger),
		fetcherConfig:              fetcherConfig,
		enableIstio:                enableIstio,
		poolPodC:                   poolPodC,
		podSpecPatch:               podSpecPatch,
		objectReaperIntervalSecond: time.Duration(executorUtils.GetObjectReaperInterval(logger, fv1.ExecutorTypePoolmgr, 5)) * time.Second,
		podReadyTimeout:            podReadyTimeoutFromEnv(gpmLogger),
		maxPendingSpecializations:  maxPendingSpecializationsFromEnv(gpmLogger),
		functionServicesEnabled:    functionServicesEnabled() && !enableIstio,
	}

	gpm.logger.V(1).Info("inside MakeGenericPoolManager")

	return gpm, nil
}

func (gpm *GenericPoolManager) Run(ctx context.Context, mgr *errgroup.Group) {
	// Pod reads go through the executor Manager cache (synced before this Runnable
	// starts), so there is no informer cache to wait for here.
	go gpm.service()
	gpm.poolPodC.InjectGpm(gpm)
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" && os.Getenv("REAP_ROUTER_ADMISSIONS") == "true" {
		mgr.Go(func() error {
			wait.UntilWithContext(ctx, func(ctx context.Context) {
				gpm.fsCache.ReapRouterAdmissions(ctx, func(ctx context.Context, name string) (*apiv1.Pod, error) {
					lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
					defer cancel()
					var pod apiv1.Pod
					err := gpm.kubernetesClient.CoreV1().RESTClient().Get().Namespace(ns).Resource("pods").Name(name).SubResource("status").Do(lookup).Into(&pod)
					if err != nil && !k8serrors.IsNotFound(err) && ctx.Err() == nil {
						gpm.logger.Error(err, "cannot check router admission owner", "pod", name)
					}
					return &pod, err
				})
			}, 30*time.Second)
			return nil
		})
	}

	mgr.Go(func() error {
		err := gpm.WebsocketStartEventChecker(ctx, gpm.kubernetesClient)
		if err != nil {
			gpm.logger.Error(err, "error in checking websocket start event from pod: ")
		}
		return nil
	})
	mgr.Go(func() error {
		err := gpm.NoActiveConnectionEventChecker(ctx, gpm.kubernetesClient) //nolint:errcheck
		if err != nil {
			gpm.logger.Error(err, "error in checking inactive event from pod: ")
		}
		return nil
	})
	mgr.Go(func() error {
		gpm.poolPodC.Run(ctx, ctx.Done(), mgr)
		return nil
	})
	// Per-image idle pool reaper (RFC-0012): bounds warm-pool economics once
	// every built package is its own image. Generic pools are never touched.
	mgr.Go(func() error {
		gpm.reapIdlePoolsLoop(ctx)
		return nil
	})

	// RFC-0026 provisioned-concurrency warmer. No-op when nil (feature
	// disabled: no env var config provided at startup).
	if gpm.provisioner != nil {
		mgr.Go(func() error {
			gpm.provisioner.Run(ctx)
			return nil
		})
	}
}

func (gpm *GenericPoolManager) GetTypeName(ctx context.Context) fv1.ExecutorType {
	return fv1.ExecutorTypePoolmgr
}

// GetFuncSvc handles callers without a pending slot, including the provisioner.
func (gpm *GenericPoolManager) GetFuncSvc(ctx context.Context, fn *fv1.Function) (*fscache.FuncSvc, error) {
	return gpm.getFuncSvc(ctx, fn, false)
}

// GetReservedFuncSvc settles an admission reservation on successful publication.
func (gpm *GenericPoolManager) GetReservedFuncSvc(ctx context.Context, fn *fv1.Function) (*fscache.FuncSvc, error) {
	return gpm.getFuncSvc(ctx, fn, true)
}

func (gpm *GenericPoolManager) getFuncSvc(ctx context.Context, fn *fv1.Function, reserved bool) (fnSvc *fscache.FuncSvc, fErr error) {
	defer func() {
		if fErr != nil {
			metrics.RecordColdStartError(ctx, fn.Name, fn.Namespace)
			return
		}

		metrics.RecordColdStart(ctx, fn.Name, fn.Namespace)
	}()

	otelUtils.SpanTrackEvent(ctx, "GetFuncSvc", otelUtils.GetAttributesForFunction(fn)...)
	logger := otelUtils.LoggerWithTraceID(ctx, gpm.logger)

	// from Func -> get Env
	logger.V(1).Info("getting environment for function", "function", fn.Name)
	env, err := gpm.getFunctionEnv(ctx, fn)
	if err != nil {
		fErr = err
		return nil, fErr
	}

	// RFC-0001 Path B: an eligible OCI-packaged function gets a per-image
	// pool whose pods mount the code as an image volume — fetcherless
	// (B-direct), or with the fetcher retained for Secrets/ConfigMaps
	// materialization (B-fetcher, RFC-0012). nil means the plain pool
	// serves it (Path A or non-OCI). A failed eligibility read fails the
	// cold start (the router retries) rather than silently pinning the
	// function to the wrong pool type in fsCache.
	var oci *ociPoolSpec
	if gpm.imageVolumeOK {
		oci, err = gpm.getFunctionOCIPool(ctx, fn, env)
		if err != nil {
			fErr = fmt.Errorf("error reading package for OCI eligibility of function %s: %w", fn.Name, err)
			return nil, fErr
		}
	}

	pool, created, err := gpm.getPool(&request{ctx: ctx, env: env, oci: oci, verifyEnv: true})
	if err != nil {
		fErr = err
		return nil, fErr
	}

	if created {
		logger.Info("created pool for the environment", "env", env.Name, "namespace", gpm.nsResolver.GetFunctionNS(env.Namespace))
	}

	// from GenericPool -> get one function container
	// (this also adds to the cache)
	logger.V(1).Info("getting function service from pool", "function", fn.Name)
	fnSvc, fErr = pool.snapshot().getFuncSvc(ctx, fn, reserved)
	if fErr == nil {
		// Ensure the function's headless Service (RFC-0002) strictly off the
		// cold-start path: the pod address has already been produced; the
		// Service only feeds the router's warm-path EndpointSlice index.
		gpm.maybeEnsureFunctionService(fn)
	}
	return fnSvc, fErr
}

func (gpm *GenericPoolManager) GetFuncSvcFromCache(ctx context.Context, fn *fv1.Function) (*fscache.FuncSvc, error) {
	otelUtils.SpanTrackEvent(ctx, "GetFuncSvcFromCache", otelUtils.GetAttributesForFunction(fn)...)
	fnSvc, err := gpm.fsCache.GetFuncSvc(ctx, &fn.ObjectMeta, fn.GetRequestPerPod(), fn.GetConcurrency())
	if ferror.IsTooManyRequests(err) {
		// The legacy data plane's concurrency-cap rejection: count it on the
		// same series as the ensureCapacity-path rejections so saturation is
		// visible regardless of which plane served the traffic.
		metrics.RecordSpecializationRejected(ctx, fn.Name, fn.Namespace)
	}
	if err == nil {
		// Self-healing for the function Service: the one-shot ensure on the
		// cold start can be lost (executor rolled mid-ensure), and a missing
		// Service means no slices — which routes every request through this
		// very RPC path, making it the natural repair point. Debounced, so the
		// steady state adds nothing.
		gpm.maybeEnsureFunctionService(fn)
	}
	return fnSvc, err
}

func (gpm *GenericPoolManager) DeleteFuncSvcFromCache(ctx context.Context, fsvc *fscache.FuncSvc) {
	otelUtils.SpanTrackEvent(ctx, "DeleteFuncSvcFromCache", fscache.GetAttributesForFuncSvc(fsvc)...)
	gpm.fsCache.DeleteFunctionSvc(ctx, fsvc)
}

// defaultMaxPendingSpecializations bounds specializations in flight per
// function when EXECUTOR_MAX_PENDING_SPECIALIZATIONS_PER_FUNCTION is unset.
// Sized well above a legitimate cold burst (the benchmark fires 10) and well
// below the 88-pod saturation storm this bound exists to stop; 0 disables.
const defaultMaxPendingSpecializations = 20

// maxPendingSpecializationsFromEnv parses
// EXECUTOR_MAX_PENDING_SPECIALIZATIONS_PER_FUNCTION, defaulting on a missing
// or unparsable value. Called once by MakeGenericPoolManager.
func maxPendingSpecializationsFromEnv(logger logr.Logger) int {
	v := os.Getenv("EXECUTOR_MAX_PENDING_SPECIALIZATIONS_PER_FUNCTION")
	if v == "" {
		return defaultMaxPendingSpecializations
	}
	n, err := strconv.Atoi(v)
	if err == nil && n < 0 {
		err = fmt.Errorf("value must be >= 0, got %d", n)
	}
	if err != nil {
		logger.Error(err, "invalid EXECUTOR_MAX_PENDING_SPECIALIZATIONS_PER_FUNCTION - using default",
			"value", v, "default", defaultMaxPendingSpecializations)
		return defaultMaxPendingSpecializations
	}
	return n
}

// ReserveCapacity implements the executor's capacityReserver facet (RFC-0002
// ensureCapacity): an atomic check-and-reserve against the function's
// concurrency cap AND the per-function in-flight specialization bound inside
// the PoolCache — still the capacity authority. The reservation is released
// by the specialization's setValue on success or MarkSpecializationFailure on
// failure. Rejections surface to the router (and client) as 429s.
func (gpm *GenericPoolManager) ReserveCapacity(ctx context.Context, fnMeta *metav1.ObjectMeta, concurrency int) error {
	err := gpm.fsCache.ReserveCapacity(crd.CacheKeyUGFromMeta(fnMeta), concurrency, gpm.maxPendingSpecializations)
	if err != nil {
		metrics.RecordSpecializationRejected(ctx, fnMeta.Name, fnMeta.Namespace)
	}
	return err
}

// BindAdmission identifies a pool slot for a router that supports release IDs.
func (gpm *GenericPoolManager) BindAdmission(svc *fscache.FuncSvc, pending bool) string {
	return gpm.fsCache.BindAdmission(svc, pending)
}

// ConfirmAdmission transfers a pending slot to its router.
func (gpm *GenericPoolManager) ConfirmAdmission(key crd.CacheKeyUG, address, id string, owner fscache.RouterOwner) bool {
	return gpm.fsCache.ConfirmAdmission(key, address, id, owner)
}

// ReleaseAdmission returns only the matching pool slot.
func (gpm *GenericPoolManager) ReleaseAdmission(key crd.CacheKeyUG, address, id string) {
	gpm.fsCache.ReleaseAdmission(key, address, id)
}

// ReleaseLocalRequest returns the slot if the original pod still owns the address.
func (gpm *GenericPoolManager) ReleaseLocalRequest(svc *fscache.FuncSvc) {
	gpm.fsCache.ReleaseLocalRequest(svc)
}

func (gpm *GenericPoolManager) UnTapService(ctx context.Context, fnMeta *metav1.ObjectMeta, svcHost string) {
	key := crd.CacheKeyUGFromMeta(fnMeta)
	otelUtils.SpanTrackEvent(ctx, "UnTapService",
		attribute.KeyValue{Key: "key", Value: attribute.StringValue(key.String())},
		attribute.KeyValue{Key: "svcHost", Value: attribute.StringValue(svcHost)})
	gpm.fsCache.MarkAvailable(key, svcHost)
}

func (gpm *GenericPoolManager) TapService(ctx context.Context, svcHost string) error {
	otelUtils.SpanTrackEvent(ctx, "TapService",
		attribute.KeyValue{Key: "svcHost", Value: attribute.StringValue(svcHost)})
	err := gpm.fsCache.TouchByAddress(svcHost)
	if err != nil {
		return err
	}
	return nil
}

func (gpm *GenericPoolManager) MarkSpecializationFailure(ctx context.Context, fnMeta *metav1.ObjectMeta) {
	key := crd.CacheKeyUGFromMeta(fnMeta)
	otelUtils.SpanTrackEvent(ctx, "MarkSpecializationFailure",
		attribute.KeyValue{Key: "key", Value: attribute.StringValue(key.String())})
	// Mark the active cold-start span errored so a failed specialization shows
	// as the failing phase in the trace (RFC-0015), complementing the
	// coldstart/specialize child span set in specializePod.
	span := trace.SpanFromContext(ctx)
	span.SetStatus(codes.Error, ferror.ReasonSpecializationFailed)
	span.SetAttributes(attribute.String("coldstart.failure_reason", ferror.ReasonSpecializationFailed))
	logger := otelUtils.LoggerWithTraceID(ctx, gpm.logger)
	logger.Info("marking specialization failure", "key", key.String())
	gpm.fsCache.MarkSpecializationFailure(key)
}

// IsValid requires the ready pod that supplied the cached address.
// A pod name and even its IP can be reused. Istio routes through a Service,
// so only direct routes also need to match the runtime address.
func (gpm *GenericPoolManager) IsValid(ctx context.Context, fsvc *fscache.FuncSvc) bool {
	otelUtils.SpanTrackEvent(ctx, "IsValid", fscache.GetAttributesForFuncSvc(fsvc)...)
	for _, obj := range fsvc.KubernetesObjects {
		if !strings.EqualFold(obj.Kind, "pod") || obj.UID == "" {
			continue
		}
		pod := &apiv1.Pod{}
		err := gpm.crClient.Get(ctx, client.ObjectKey{Namespace: obj.Namespace, Name: obj.Name}, pod)
		if err != nil || pod.UID != obj.UID || !utils.IsReadyPod(pod) || lostRuntime(pod) {
			continue
		}
		if !gpm.enableIstio && fsvc.Address != podRuntimeAddress(pod.Status.PodIP) {
			continue
		}
		gpm.logger.V(1).Info("valid address", "address", fsvc.Address, "function", fsvc.Function, "executor", string(fsvc.Executor))
		return true
	}
	return false
}

// RefreshFuncPods deletes the function's specialized pods — every generation's —
// so the next request re-specializes a warm pod. This is the ExecutorType
// interface entry point, reached from the cms Secret/ConfigMap reconcilers on a
// content change. It deliberately recycles alias-retained (RFC-0025) generations
// too: Secrets/ConfigMaps are referenced by NAME (their contents are not part of
// a FunctionVersion snapshot), and retained pods are exempt from the idle reaper
// (versionretain), so this refresh is the only path that ever gets rotated
// Secret/ConfigMap data into an alias-pinned version's pods — sparing them here
// would leave e.g. revoked credentials live indefinitely. The Function
// reconciler's spec-change refresh instead goes through refreshFuncPods
// (funchandlers.go), which spares retained generations.
func (gpm *GenericPoolManager) RefreshFuncPods(ctx context.Context, logger logr.Logger, f fv1.Function) error {
	return gpm.refreshFuncPodsFiltered(ctx, logger, f, nil, 0)
}

// RefreshVersionPods refreshes a configuration reference absent from the live
// Function. The generation also selects pods specialized before publication.
func (gpm *GenericPoolManager) RefreshVersionPods(ctx context.Context, logger logr.Logger, v *fv1.FunctionVersion) error {
	if v.Spec.FunctionGeneration <= 0 {
		return fmt.Errorf("missing generation on version %s/%s", v.Namespace, v.Name)
	}
	fn := fv1.Function{Name: v.Spec.FunctionName, Namespace: v.Namespace, UID: v.Spec.FunctionUID}
	return gpm.refreshFuncPodsFiltered(ctx, logger, fn, nil, v.Spec.FunctionGeneration)
}

// refreshSparesPod reports whether a refresh driven by the live Function f must
// leave a listed specialized pod alone: the pod belongs to a generation OTHER
// than f's own that a live FunctionAlias still pins (RFC-0025 warm rollback —
// deleting it would knock out the pinned version's warm capacity and 5xx
// in-flight alias traffic on every live deploy). retained is
// versionretain.View.Retained (or nil = spare nothing, the pre-RFC-0025
// behaviour).
//
// Pods of f's OWN generation are never spared, retained or not: the refresh is
// the only mechanism that recycles the live generation's stale-spec pods (a
// just-bumped spec, env update, rotated ConfigMap), and a pod labelled with the
// new live generation re-specializes to an identical spec anyway. A pod with a
// missing or unparsable fv1.FUNCTION_GENERATION label recycles too: the only
// path that labels a specialized pod (choosePod's relabel via
// specializedPodLabels, gp_pod.go) has stamped the generation since RFC-0002,
// which predates versioning — so a label-less pod is pre-migration legacy and
// cannot be a pinned version's pod.
func refreshSparesPod(podLabels map[string]string, f *fv1.Function, retained func(uid k8sTypes.UID, gen int64) bool) bool {
	if retained == nil {
		return false
	}
	genStr, ok := podLabels[fv1.FUNCTION_GENERATION]
	if !ok {
		return false
	}
	gen, err := strconv.ParseInt(genStr, 10, 64)
	if err != nil {
		return false
	}
	if gen == f.Generation {
		return false
	}
	return retained(f.UID, gen)
}

// refreshFuncPodsFiltered is RefreshFuncPods' body with the RFC-0025 retain
// filter injected: pods whose generation label names an alias-retained
// generation other than f's own survive the refresh (see refreshSparesPod).
// The predicate is a parameter — not read from gpm.retainedFn — so each caller
// states explicitly whether it spares (Function reconciler) or recycles
// everything (cms Secret/ConfigMap refresh, nil).
func (gpm *GenericPoolManager) refreshFuncPodsFiltered(ctx context.Context, logger logr.Logger, f fv1.Function, retained func(uid k8sTypes.UID, gen int64) bool, onlyGeneration int64) error {

	// A pinned version may still use an earlier Environment. Scope by
	// Function UID so a same-name replacement cannot inherit this refresh.
	if f.UID == "" {
		return fmt.Errorf("cannot refresh pods for function %s/%s without a UID", f.Namespace, f.Name)
	}
	funcLabels := labels.Set{
		fv1.EXECUTOR_TYPE:      string(fv1.ExecutorTypePoolmgr),
		"managed":              "false",
		fv1.FUNCTION_NAME:      f.Name,
		fv1.FUNCTION_UID:       string(f.UID),
		fv1.FUNCTION_NAMESPACE: f.Namespace,
	}

	if onlyGeneration > 0 {
		funcLabels[fv1.FUNCTION_GENERATION] = strconv.FormatInt(onlyGeneration, 10)
	}
	podList, err := gpm.kubernetesClient.CoreV1().Pods(gpm.nsResolver.GetFunctionNS(f.Namespace)).List(ctx, metav1.ListOptions{
		LabelSelector: funcLabels.AsSelector().String(),
	})

	if err != nil {
		return err
	}

	for _, po := range podList.Items {
		if refreshSparesPod(po.Labels, &f, retained) {
			logger.V(1).Info("refresh sparing alias-retained generation's pod",
				"pod", po.Name,
				"pod_generation", po.Labels[fv1.FUNCTION_GENERATION],
				"function", f.Name,
				"namespace", f.Namespace,
				"live_generation", f.Generation)
			continue
		}
		err := gpm.kubernetesClient.CoreV1().Pods(po.Namespace).Delete(ctx, po.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &po.UID},
		})
		if err != nil && !k8serrors.IsNotFound(err) {
			return err
		}
		gpm.fsCache.RetirePoolPod(po.UID)
	}

	return nil
}

// Keep processing independent pools and pods after a failure. The
// first error prevents a partial pass from authorizing a broad sweep.
type adoptionPass struct {
	sync.WaitGroup
	once sync.Once
	err  error
}

func (a *adoptionPass) fail(err error) {
	if err != nil {
		a.once.Do(func() { a.err = err })
	}
}

func (gpm *GenericPoolManager) AdoptExistingResources(ctx context.Context) error {
	wg := &adoptionPass{}

	envMap := gpm.adoptPools(ctx, wg)
	gpm.adoptPerImagePoolDeployments(ctx, wg)
	gpm.adoptFunctionServices(ctx, &wg.WaitGroup)
	gpm.adoptSpecializedPods(ctx, wg, envMap)

	wg.Wait()
	return errors.Join(wg.err, ctx.Err())
}

// adoptPools re-creates (and thereby re-stamps) each environment's plain warm
// pool, and returns the env map keyed by namespace/name for the specialized-pod
// adoption pass.
func (gpm *GenericPoolManager) adoptPools(ctx context.Context, wg *adoptionPass) map[string]fv1.Environment {
	envMap := make(map[string]fv1.Environment)

	for _, namespace := range utils.DefaultNSResolver().FissionResourceNamespaces() {
		envs, err := gpm.fissionClient.CoreV1().Environments(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			// Other namespaces can still adopt their warm pods.
			wg.fail(err)
			gpm.logger.Error(err, "error getting environment list", "namespace", namespace)
			continue
		}

		for i := range envs.Items {
			env := envs.Items[i]

			if getEnvPoolSize(&env) > 0 {
				wg.Go(func() {
					_, created, err := gpm.getPool(&request{ctx: ctx, env: &env})
					if err != nil {
						wg.fail(err)
						gpm.logger.Error(err, "adopt pool failed")
					}
					if created {
						gpm.logger.Info("created pool for the environment", "env", env.Name, "namespace", gpm.nsResolver.GetFunctionNS(env.Namespace))
					}
				})
			}

			// create environment map for later use
			key := k8sCache.MetaObjectToName(&env.ObjectMeta).String()
			envMap[key] = env
		}
	}
	return envMap
}

// adoptPerImagePoolDeployments re-stamps the instanceID annotation of per-image
// (RFC-0001 Path B) pool deployments. They are created lazily on the first
// request, so adoptPools (which adopts each env's plain pool via getPool) never
// refreshes their annotation — and the post-adopt reaper deletes any poolmgr
// deployment with a stale instanceID. Adopt them in place here; the pool object
// re-attaches to the deployment on the next request for its image.
func (gpm *GenericPoolManager) adoptPerImagePoolDeployments(ctx context.Context, wg *adoptionPass) {
	l := map[string]string{
		fv1.EXECUTOR_TYPE: string(fv1.ExecutorTypePoolmgr),
	}

	perImageSelector := labels.Set(l).AsSelector().String() + "," + fv1.POOL_OCI_IMAGE_HASH
	for _, namespace := range gpm.nsResolver.FunctionNamespaces() {
		deployList, err := gpm.kubernetesClient.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: perImageSelector,
		})
		if err != nil {
			wg.fail(err)
			gpm.logger.Error(err, "error listing per-image pool deployments for adoption", "namespace", namespace)
			continue
		}
		for i := range deployList.Items {
			depl := &deployList.Items[i]
			if depl.DeletionTimestamp != nil || depl.UID == "" || depl.Labels[fv1.ENVIRONMENT_UID] == "" || depl.Labels[fv1.POOL_OCI_IMAGE_HASH] == "" {
				continue
			}
			wg.Go(func() {
				// Do not mark a replacement that reused the listed name.
				patch := fmt.Sprintf(`{"metadata":{"uid":%q,"annotations":{"%s":%q}}}`, depl.UID, fv1.EXECUTOR_INSTANCEID_LABEL, gpm.instanceID)
				adopted, err := gpm.kubernetesClient.AppsV1().Deployments(depl.Namespace).Patch(ctx, depl.Name, k8sTypes.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{})
				if err != nil {
					wg.fail(err)
					gpm.logger.Error(err, "error adopting per-image pool deployment", "deployment", depl.Name, "ns", depl.Namespace)
					return
				}
				image := imageDeploymentFrom(adopted)
				select {
				case gpm.requestChannel <- &request{requestType: TRACK_IMAGE_POOL, image: &image}:
				case <-ctx.Done():
				}
			})
		}
	}
}

// adoptSpecializedPods re-stamps every active poolmgr pod's instanceID annotation
// and re-registers specialized pods (managed=false) into the fsCache from their
// labels/annotations, so functions keep being served across an executor restart.
func (gpm *GenericPoolManager) adoptSpecializedPods(ctx context.Context, wg *adoptionPass, envMap map[string]fv1.Environment) {
	l := map[string]string{
		fv1.EXECUTOR_TYPE: string(fv1.ExecutorTypePoolmgr),
	}

	// FunctionNamespaces, not FissionResourceNamespaces: pool pods live in the
	// FUNCTION namespace (GetFunctionNS), and the post-adopt reaper sweeps a
	// superset of it. Iterating the CR namespaces here meant a split-namespace
	// install (FISSION_FUNCTION_NAMESPACE set) adopted NOTHING while the
	// reaper deleted everything — adopt coverage must be ⊇ what cleanup can
	// reach, and this is the set that makes that hold.
	for _, namespace := range gpm.nsResolver.FunctionNamespaces() {
		podList, err := gpm.kubernetesClient.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: labels.Set(l).AsSelector().String(),
		})

		if err != nil {
			wg.fail(err)
			gpm.logger.Error(err, "error getting pod list", "namespace", namespace)
			continue
		}

		for i := range podList.Items {
			pod := &podList.Items[i]
			// Active, not Ready: a pod that blips not-Ready during the ≤30s
			// adopt window must still be adopted — an fsCache entry is what
			// gives the idle reaper ownership of it, and IsValid already
			// gates every cached hand-out on live readiness. Skipping it
			// here meant the post-adopt reaper deleted it instead (the
			// annotation was never re-stamped), turning a readiness blip
			// into a killed warm pod.
			// A new process can already be Ready at the same IP while the
			// pod controller still has its cleanup queued. Leave it unclaimed.
			if !IsPodActive(pod) || lostRuntime(pod) {
				continue
			}

			wg.Go(func() {
				// avoid too many requests arrive Kubernetes API server at the same time.
				time.Sleep(time.Duration(rand.Intn(30)) * time.Millisecond)

				// stamp re-marks the pod as owned by THIS executor instance,
				// which is exactly what shields it from CleanupPods. It runs
				// AFTER the adoption checks below for specialized pods:
				// stamping first and then failing a check minted a class of
				// pods that were protected from cleanup but never registered
				// in fsCache — invisible to the idle reaper, leaked until a
				// human noticed. Confirmed stale pods stay unstamped for cleanup.
				// Transient read or write errors suppress the sweep.
				stamp := func(p *apiv1.Pod) (*apiv1.Pod, bool) {
					// Preserve the UID read with the function labels and address.
					// A replacement cannot inherit the listed pod's cache entry.
					patch := fmt.Sprintf(`{"metadata":{"uid":%q,"annotations":{"%s":%q}}}`, p.UID, fv1.EXECUTOR_INSTANCEID_LABEL, gpm.instanceID)
					claimed, perr := gpm.kubernetesClient.CoreV1().Pods(p.Namespace).Patch(ctx, p.Name, k8sTypes.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{})
					if perr != nil {
						wg.fail(perr)
						gpm.logger.Error(perr, "error patching executor instance ID of pod", "pod", p.Name, "ns", p.Namespace)
						return nil, false
					}
					return claimed, true
				}

				// for unspecialized (warm generic) pod, the annotation is all
				// there is to adopt.
				if pod.Labels["managed"] == "true" {
					stamp(pod)
					return
				}

				fnName, ok1 := pod.Labels[fv1.FUNCTION_NAME]
				fnNS, ok2 := pod.Labels[fv1.FUNCTION_NAMESPACE]
				fnUID, ok3 := pod.Labels[fv1.FUNCTION_UID]
				fnRV, ok4 := pod.Annotations[fv1.FUNCTION_RESOURCE_VERSION]
				envName, ok5 := pod.Labels[fv1.ENVIRONMENT_NAME]
				envNS, ok6 := pod.Labels[fv1.ENVIRONMENT_NAMESPACE]
				svcHost, ok7 := pod.Annotations[fv1.ANNOTATION_SVC_HOST]
				env, ok8 := envMap[fmt.Sprintf("%s/%s", envNS, envName)]
				if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 || !ok8 {
					gpm.logger.Info("failed to adopt pod for function due to lack of necessary information",
						"pod", pod.Name, "labels", pod.Labels, "annotations", pod.Annotations,
						"env", env.Name)
					return
				}
				// The pod must belong to the LIVE environment on its CURRENT
				// runtime: adopting across a delete+recreate, or across an
				// env change that landed while the executor was down,
				// registers a pod whose runtime predates the CR. Skip (no
				// stamp) -> the post-adopt reaper recycles it. Shared with
				// the RS-cleanup path (envLabelsMatchLiveEnv) so the two
				// cannot disagree about which pods deserve to live.
				if !envLabelsMatchLiveEnv(pod.Labels, &env) {
					gpm.logger.Info("not adopting pod: its labels no longer describe the live environment",
						"pod", pod.Name,
						"podEnvUID", pod.Labels[fv1.ENVIRONMENT_UID], "liveEnvUID", string(env.UID),
						"podEnvRuntimeHash", pod.Labels[fv1.ENVIRONMENT_RUNTIME_HASH], "liveEnvRuntimeHash", envRuntimeHash(&env))
					return
				}
				// Older pods may lack a generation label. Resolve their key
				// before stamping so a failed lookup leaves them reclaimable.
				retain := 0
				fnGen, parseErr := strconv.ParseInt(pod.Labels[fv1.FUNCTION_GENERATION], 10, 64)
				var fn fv1.Function
				if parseErr != nil || fnGen <= 0 {
					live, err := gpm.fissionClient.CoreV1().Functions(fnNS).Get(ctx, fnName, metav1.GetOptions{})
					if err != nil || string(live.UID) != fnUID {
						if err != nil && !k8serrors.IsNotFound(err) {
							wg.fail(err)
						}
						gpm.logger.Info("cannot verify legacy pod owner", "pod", pod.Name, "function", fnName, "namespace", fnNS, "error", err)
						return
					}
					fn = *live
					fnGen = fn.Generation
				} else if gpm.crClient != nil {
					key := client.ObjectKey{Namespace: fnNS, Name: fnName}
					if err := gpm.crClient.Get(ctx, key, &fn); err != nil || string(fn.UID) != fnUID {
						if err != nil && !k8serrors.IsNotFound(err) {
							wg.fail(err)
						}
						gpm.logger.Info("cannot verify pod owner", "pod", pod.Name, "function", fnName, "namespace", fnNS, "error", err)
						return
					}
				}
				if fn.Generation == fnGen {
					retain = fn.GetRetainPods()
				}
				if gpm.crClient != nil {
					spec, err := gpm.adoptionSpec(ctx, &fn, fnGen)
					if err != nil {
						if !errors.Is(err, errNoSnapshot) {
							wg.fail(err)
						}
						gpm.logger.V(1).Info("cannot verify pod generation", "pod", pod.Name, "reason", err.Error())
						return
					}
					revision, err := configRevision(ctx, gpm.crClient, fnNS, spec)
					if err != nil || revision != pod.Annotations[configRevisionAnnotation] {
						wg.fail(err)
						gpm.logger.Info("skipping pod with changed or unverified configuration", "pod", pod.Name, "namespace", pod.Namespace)
						return
					}
				}

				// A UID precondition cannot detect a restart between the list
				// and the patch. Inspect the status returned by the API server.
				claimed, ok := stamp(pod)
				if !ok || lostRuntime(claimed) {
					return
				}
				pod = claimed
				var fnLabels map[string]string
				if v := pod.Labels[fv1.FUNCTION_VERSION]; v != "" {
					fnLabels = map[string]string{fv1.FUNCTION_VERSION: v}
				}
				fsvc := fscache.FuncSvc{
					Name: pod.Name,
					Function: &metav1.ObjectMeta{
						Name:            fnName,
						Namespace:       fnNS,
						UID:             k8sTypes.UID(fnUID),
						ResourceVersion: fnRV,
						Generation:      fnGen,
						Labels:          fnLabels,
					},
					Environment: &env,
					Address:     svcHost,
					KubernetesObjects: []apiv1.ObjectReference{
						{
							Kind:            "pod",
							Name:            pod.Name,
							APIVersion:      pod.APIVersion,
							Namespace:       pod.Namespace,
							ResourceVersion: pod.ResourceVersion,
							UID:             pod.UID,
						},
					},
					Executor: fv1.ExecutorTypePoolmgr,
					CPULimit: podCPUThreshold(pod),
					Ctime:    time.Now(),
					Atime:    time.Now(),
				}

				gpm.fsCache.AdoptPoolPod(fsvc, retain)
				gpm.logger.Info("adopt function pod",
					"pod", pod.Name, "labels", pod.Labels, "annotations", pod.Annotations)
			})
		}
	}
}

func (gpm *GenericPoolManager) CleanupOldExecutorObjects(ctx context.Context) {
	gpm.logger.Info("Poolmanager starts to clean orphaned resources", "instanceID", gpm.instanceID)

	var errs error
	listOpts := metav1.ListOptions{
		LabelSelector: labels.Set(map[string]string{fv1.EXECUTOR_TYPE: string(fv1.ExecutorTypePoolmgr)}).AsSelector().String(),
	}

	err := reaper.CleanupDeployments(ctx, gpm.logger, gpm.kubernetesClient, gpm.instanceID, listOpts)
	if err != nil {
		errs = errors.Join(errs, err)
	}

	err = reaper.CleanupPods(ctx, gpm.logger, gpm.kubernetesClient, gpm.instanceID, listOpts)
	if err != nil {
		errs = errors.Join(errs, err)
	}

	// Adoption already removed confirmed orphans. A second sweep would
	// delete live Services on a failed owner lookup or conflicting update.
	if !gpm.serviceAdoptionAttempted {
		opts := metav1.ListOptions{LabelSelector: functionServiceLabels().AsSelector().String()}
		if err := reaper.CleanupServices(ctx, gpm.logger, gpm.kubernetesClient, gpm.instanceID, opts); err != nil {
			errs = errors.Join(errs, err)
		}
	}

	if errs != nil {
		// TODO retry reaper; logged and ignored for now
		gpm.logger.Error(errs, "Failed to cleanup old executor objects")
	}
}

// service is the pool-manager actor: it owns gpm.pools and serializes every
// access to it through gpm.requestChannel.
func (gpm *GenericPoolManager) service() {
	for req := range gpm.requestChannel {
		switch req.requestType {
		case GET_POOL:
			gpm.handleGetPool(req)
		case CLEANUP_POOL:
			gpm.handleCleanupPool(req)
		case GET_ENV_POOLS:
			gpm.handleGetEnvPools(req)
		case TRACK_IMAGE_POOL:
			gpm.trackImageDeployment(*req.image)
		case REAP_IDLE_POOLS:
			gpm.handleReapIdlePools(req)
		}
	}
}

// handleGetPool returns the env's pool (plain, or per-image when req.oci is
// set), creating and seeding it on first use.
func (gpm *GenericPoolManager) handleGetPool(req *request) {
	// Package resolution can run across an Environment change. Check
	// inside the actor so an older request cannot recreate a retired pool.
	if req.verifyEnv {
		current, err := gpm.environmentSnapshot(req.ctx, client.ObjectKeyFromObject(req.env))
		if err != nil {
			req.responseChannel <- &response{error: err}
			return
		}
		if current.UID != req.env.UID || current.ResourceVersion != req.env.ResourceVersion {
			req.responseChannel <- &response{error: fmt.Errorf("environment %s/%s changed during pool lookup", req.env.Namespace, req.env.Name)}
			return
		}
	}
	if getEnvPoolSize(req.env) == 0 {
		req.responseChannel <- &response{error: fmt.Errorf("environment %s/%s has pool size zero", req.env.Namespace, req.env.Name)}
		return
	}
	var err error
	created := false
	imageHash := ""
	if req.oci != nil {
		imageHash = ociPoolHash(req.oci)
	}
	key := poolKey(req.env.UID, imageHash)
	pool, ok := gpm.pools[key]
	if !ok {
		// To support backward compatibility, if envs are created in default ns, we go ahead
		// and create pools in fission-function ns as earlier.
		ns := gpm.nsResolver.GetFunctionNS(req.env.Namespace)
		pool = MakeGenericPool(gpm.logger, gpm.fissionClient, gpm.kubernetesClient,
			gpm.metricsClient, req.env, ns, gpm.fsCache,
			gpm.fetcherConfig, gpm.instanceID, gpm.enableIstio, gpm.podSpecPatch, gpm.crClient, req.oci,
			gpm.podReadyTimeout)
		err = pool.setup(req.ctx)
		if err != nil {
			pool.readyPodQueue.ShutDown()
			req.responseChannel <- &response{error: err}
			return
		}
		gpm.pools[key] = pool
		delete(gpm.unattachedImages, pool.deployment.UID)
		// Publish the pool's readyPodQueue so the Pod reconciler can feed it
		// warm pods. Keyed by pool key, read lock-free from the reconciler.
		gpm.readyPodQueues.Store(key, pool.readyPodQueue)
		// Seed the queue with already-Running warm pods. The reconciler only
		// sees pods that change after the queue is published, so existing pods
		// (executor restart, or adopting an existing pool deployment) would
		// otherwise never be enqueued — mirrors the old informer's list-on-sync.
		// This is one-shot pool initialization (a fast cache read), not request
		// work, so it must not ride the request context: if the triggering
		// request is cancelled here the pool would stay published-but-unseeded
		// and later callers find the existing pool and skip the seed.
		gpm.seedReadyPodQueue(context.Background(), req.env, imageHash, pool.readyPodQueue)
		created = true
	}
	// Touch the pool's activity clock (every specialization starts with a
	// GET_POOL, and this handler is serialized with the reap pass, so a
	// just-touched pool can never be reaped out from under the request).
	pool.lastActive.Store(time.Now().UnixNano())
	req.responseChannel <- &response{pool: pool, created: created}
}

// handleCleanupPool destroys every pool an env owns: its plain pool plus any
// per-image pools (RFC-0001 Path B). The caller doesn't wait for a response.
func (gpm *GenericPoolManager) handleCleanupPool(req *request) {
	env := *req.env
	gpm.logger.Info("destroying pools",
		"environment", env.Name,
		"namespace", env.Namespace)

	found := false
	for key, pool := range gpm.pools {
		if !envPoolKeyPrefixMatch(key, req.env.UID) {
			continue
		}
		found = true
		delete(gpm.pools, key)
		gpm.readyPodQueues.Delete(key)
		if pool != nil {
			// The caller returns as soon as this actor accepts the request.
			// Give each deletion its own bounded lifetime.
			destroyCtx, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), 30*time.Second)
			err := pool.destroy(destroyCtx)
			cancel()
			if err != nil {
				gpm.logger.Error(err, "failed to destroy pool",
					"environment", env.Name,
					"namespace", env.Namespace,
					"poolKey", key)
			}
		}
	}
	if !found {
		gpm.logger.Info("pool already removed", "environment", env.Name, "namespace", env.Namespace)
	}
}

// handleGetEnvPools answers with every live pool of an env (plain + per-image).
func (gpm *GenericPoolManager) handleGetEnvPools(req *request) {
	pools := make([]*GenericPool, 0, 1)
	for key, pool := range gpm.pools {
		if envPoolKeyPrefixMatch(key, req.env.UID) {
			pools = append(pools, pool)
		}
	}
	req.responseChannel <- &response{pools: pools}
}

// lookup lets a caller leave while the manager is busy with another pool.
// Each accepted request gets one reply. Buffer it so a late reply cannot
// block the manager after the caller has left.
func (gpm *GenericPoolManager) lookup(req *request) *response {
	if err := req.ctx.Err(); err != nil {
		return &response{error: err}
	}
	req.responseChannel = make(chan *response, 1)
	select {
	case gpm.requestChannel <- req:
	case <-req.ctx.Done():
		return &response{error: req.ctx.Err()}
	}
	select {
	case resp := <-req.responseChannel:
		return resp
	case <-req.ctx.Done():
		return &response{error: req.ctx.Err()}
	}
}

func (gpm *GenericPoolManager) getPool(req *request) (*GenericPool, bool, error) {
	otelUtils.SpanTrackEvent(req.ctx, "getPool", otelUtils.GetAttributesForEnv(req.env)...)
	req.requestType = GET_POOL
	resp := gpm.lookup(req)
	return resp.pool, resp.created, resp.error
}

// getEnvPools returns every live pool of an env: the plain pool plus any
// per-image pools (RFC-0001 Path B).
func (gpm *GenericPoolManager) getEnvPools(ctx context.Context, env *fv1.Environment) ([]*GenericPool, error) {
	resp := gpm.lookup(&request{ctx: ctx, requestType: GET_ENV_POOLS, env: env})
	return resp.pools, resp.error
}

func (gpm *GenericPoolManager) cleanupPool(ctx context.Context, env *fv1.Environment) {
	otelUtils.SpanTrackEvent(ctx, "cleanupPool", otelUtils.GetAttributesForEnv(env)...)
	gpm.requestChannel <- &request{
		ctx:         ctx,
		requestType: CLEANUP_POOL,
		env:         env,
	}
}

// markFuncDeleted marks a function's pool service entries deleted in the fsCache
// so the idle reaper recycles its specialized pods. Driven by the Function
// reconciler on delete.
func (gpm *GenericPoolManager) markFuncDeleted(key crd.CacheKeyUG) {
	gpm.fsCache.MarkFuncDeleted(key)
	gpm.deleteFnSvcEnsuredForUID(key.UID)
}

// deleteFnSvcEnsuredForUID drops every fnSvcEnsured debounce entry for a
// deleted function's UID, across every version -- fnSvcKey composes (UID,
// version), and a delete only knows the UID (crd.CacheKeyUG carries no
// version), so a plain Delete(uid) can no longer find every per-version key.
// Cost is one full Range per function delete, an infrequent path.
func (gpm *GenericPoolManager) deleteFnSvcEnsuredForUID(uid k8sTypes.UID) {
	gpm.fnSvcEnsured.Range(func(k, _ any) bool {
		if key, ok := k.(fnSvcKey); ok && key.uid == uid {
			gpm.fnSvcEnsured.Delete(k)
		}
		return true
	})
}

// processReplicaSet reaps a pool's specialized pods when its ReplicaSet has
// scaled to zero. Driven by the ReplicaSet reconciler; delegates to the pool pod
// controller, which owns the specialized-pod cleanup queue.
func (gpm *GenericPoolManager) processReplicaSet(ctx context.Context, rs *appsv1.ReplicaSet) error {
	return gpm.poolPodC.processRS(ctx, rs)
}

// readyPodEnqueueDelay debounces a warm pod's entry into its readyPodQueue.
// The 2021-era value was 100ms (#1890, an informer-settle guard with no stated
// derivation); today choosePod re-reads the pod from the cache and claims it
// with a verified relabel patch, and a pod dequeued too early lands on the
// not-ready requeue path (expoDelay backoff) and self-corrects — so the delay
// only needs to cover the common cache-settle case, not guarantee it. Every
// 10ms here is 10ms of pool-refill latency added to each queued cold start
// once the pool is exhausted (visible in the cold-burst benchmark scenarios).
const readyPodEnqueueDelay = 10 * time.Millisecond

// enqueueReadyPod adds a warm pod's key to its pool's readyPodQueue (looked up
// by pool key — env UID, plus image hash for per-image pools). Driven by the
// readyPod reconciler. A pool that no longer exists (race with destroy) is
// simply skipped — its queue is gone and choosePod won't run.
func (gpm *GenericPoolManager) enqueueReadyPod(queueKey, podKey string) {
	if q, ok := gpm.readyPodQueues.Load(queueKey); ok {
		q.(*readyPodQueue).AddAfter(podKey, readyPodEnqueueDelay)
	}
}

// seedReadyPodQueue enqueues an environment's already-Running warm pods into a
// freshly-published readyPodQueue, so choosePod isn't left blocked on an empty
// queue when pods were Running before the queue existed (executor restart, or
// adopting an existing pool deployment). The readyPodQueue dedups, so any overlap
// with the reconciler's own events is harmless. imageHash scopes the seed to
// one pool's pods: per-image pools select on their POOL_OCI_IMAGE_HASH label;
// the plain pool requires the label to be absent, so it never steals an
// image-volume pod (which has no fetcher and must not serve fetcher-path
// functions).
func (gpm *GenericPoolManager) seedReadyPodQueue(ctx context.Context, env *fv1.Environment, imageHash string, queue *readyPodQueue) {
	ns := gpm.nsResolver.GetFunctionNS(env.Namespace)
	selector := labels.SelectorFromSet(labels.Set{
		fv1.EXECUTOR_TYPE:   string(fv1.ExecutorTypePoolmgr),
		fv1.ENVIRONMENT_UID: string(env.UID),
		"managed":           "true",
	})
	if imageHash != "" {
		req, err := labels.NewRequirement(fv1.POOL_OCI_IMAGE_HASH, selection.Equals, []string{imageHash})
		if err != nil {
			gpm.logger.Error(err, "failed to build image-hash selector", "env", env.Name)
			return
		}
		selector = selector.Add(*req)
	} else {
		req, err := labels.NewRequirement(fv1.POOL_OCI_IMAGE_HASH, selection.DoesNotExist, nil)
		if err != nil {
			gpm.logger.Error(err, "failed to build image-hash selector", "env", env.Name)
			return
		}
		selector = selector.Add(*req)
	}
	podList := &apiv1.PodList{}
	if err := gpm.crClient.List(ctx, podList, client.InNamespace(ns),
		client.MatchingLabelsSelector{Selector: selector}); err != nil {
		gpm.logger.Error(err, "failed to seed ready pod queue", "env", env.Name, "namespace", env.Namespace)
		return
	}
	for i := range podList.Items {
		pod := &podList.Items[i]
		if pod.Status.Phase != apiv1.PodRunning {
			continue
		}
		key, err := k8sCache.MetaNamespaceKeyFunc(pod)
		if err != nil {
			continue
		}
		queue.AddAfter(key, readyPodEnqueueDelay)
	}
}

// reconcileEnvPool brings an environment's warm pools to their desired state:
// ensure the plain pool exists, destroy every pool if the pool size is zero,
// otherwise update each pool deployment (the plain pool plus any per-image
// Path B pools). Driven by the Environment reconciler on create/update
// (replacing poolpodcontroller's envCreateUpdateQueue handler).
func (gpm *GenericPoolManager) reconcileEnvPool(ctx context.Context, env *fv1.Environment) error {
	log := gpm.logger.WithValues("env", env.Name, "namespace", env.Namespace)
	gpm.envCacheMu.Lock()
	gpm.functionEnv.Upsert(client.ObjectKeyFromObject(env), env)
	gpm.envCacheMu.Unlock()
	if getEnvPoolSize(env) == 0 {
		log.Info("pool size is zero, cleaning up pool")
		gpm.cleanupPool(ctx, env)
		return nil
	}
	if _, _, err := gpm.getPool(&request{ctx: ctx, env: env}); err != nil {
		return err
	}
	// An image pool may already exist when the plain pool is created.
	pools, err := gpm.getEnvPools(ctx, env)
	if err != nil {
		return err
	}
	var errs error
	for _, pool := range pools {
		errs = errors.Join(errs, pool.updatePoolDeployment(ctx, env))
	}
	if errs != nil {
		return errs
	}
	// Specialized pods on the OLD template are recycled by the ReplicaSet →
	// cleanup path — which since RFC-0028 keys on the ENVIRONMENT_GENERATION
	// template label, so only an env-spec change (this function's trigger)
	// recycles them; an executor-side template roll leaves them serving.
	return nil
}

// cleanupEnvPool destroys an environment's pool and reaps its specialized pods.
// Driven by the Environment reconciler on delete (replacing the envDeleteQueue
// handler); it uses the last-seen Environment since the live object is gone.
func (gpm *GenericPoolManager) cleanupEnvPool(ctx context.Context, env *fv1.Environment) {
	gpm.logger.V(1).Info("env delete: destroying pool and reaping specialized pods",
		"env", env.Name, "namespace", env.Namespace)
	key := client.ObjectKeyFromObject(env)
	gpm.envCacheMu.Lock()
	if current, err := gpm.functionEnv.Get(key); err == nil && current.UID == env.UID {
		gpm.functionEnv.Delete(key)
	}
	gpm.envCacheMu.Unlock()
	gpm.cleanupPool(ctx, env)
	gpm.poolPodC.cleanupSpecializedPodsForEnv(ctx, env)
}

func (gpm *GenericPoolManager) getFunctionEnv(ctx context.Context, fn *fv1.Function) (*fv1.Environment, error) {
	otelUtils.SpanTrackEvent(ctx, "getFunctionEnv", otelUtils.GetAttributesForFunction(fn)...)

	// Defence in depth for GHSA-cvw6-gfvv-953q — the admission webhook
	// already rejects this at submit time, but a stale Function object
	// from an upgrade-before-webhook-restart window (or a cluster running
	// with failurePolicy=ignore) could still reach this path.
	if envNs := fn.Spec.Environment.Namespace; envNs != "" && envNs != fn.Namespace {
		return nil, fmt.Errorf("cross-namespace environment reference is not allowed: fn.namespace=%s env.namespace=%s",
			fn.Namespace, envNs)
	}

	return gpm.environmentSnapshot(ctx, client.ObjectKey{Namespace: fn.Namespace, Name: fn.Spec.Environment.Name})
}

// Cache by Environment so every referring function sees a reconciliation
// immediately. Function status writes still leave the cache intact (#3596).
func (gpm *GenericPoolManager) environmentSnapshot(ctx context.Context, key client.ObjectKey) (*fv1.Environment, error) {
	// Keep a slow cache fill from republishing an object after cleanup.
	gpm.envCacheMu.RLock()
	defer gpm.envCacheMu.RUnlock()
	if env, err := gpm.functionEnv.Get(key); err == nil {
		return env, nil
	}
	env := &fv1.Environment{}
	if err := gpm.crClient.Get(ctx, key, env); err != nil {
		return nil, err
	}
	if previous, err := gpm.functionEnv.Set(key, env); err != nil {
		return previous, nil // another reader filled the same entry
	}
	return env, nil
}

// IdleStrategy returns the poolmgr idle-reaping strategy (delete idle warm
// pods), run by the shared idle reaper.
func (gpm *GenericPoolManager) IdleStrategy() idle.Strategy {
	return idle.NewPoolDeleteStrategy(gpm.logger, gpm.fissionClient, gpm.fsCache, gpm.kubernetesClient,
		gpm.defaultIdlePodReapTime, gpm.objectReaperIntervalSecond, gpm.functionServicesEnabled, gpm.retainedFn)
}

// SetVersionRetain wires the RFC-0025 alias-retain view's Retained method (or
// any equivalent func) into the idle reaper's drain decision — see
// IdleStrategy and idle.PoolDeleteStrategy.retained. Called once from
// start.go after both the pool manager and the view exist. Not calling it
// (e.g. in tests that construct a GenericPoolManager directly) keeps the
// pre-RFC-0025 behaviour: every non-latest generation drains.
func (gpm *GenericPoolManager) SetVersionRetain(retained func(uid k8sTypes.UID, gen int64) bool) {
	gpm.retainedFn = retained
}

// WebsocketStartEventChecker watches the first connection on each pod.
func (gpm *GenericPoolManager) WebsocketStartEventChecker(ctx context.Context, kubeClient kubernetes.Interface) error {
	return gpm.watchWebsocketEvents(ctx, kubeClient, "WsConnectionStarted")
}

// NoActiveConnectionEventChecker watches the last connection close.
func (gpm *GenericPoolManager) NoActiveConnectionEventChecker(ctx context.Context, kubeClient kubernetes.Interface) error {
	return gpm.watchWebsocketEvents(ctx, kubeClient, "NoActiveConnections")
}

func (gpm *GenericPoolManager) watchWebsocketEvents(ctx context.Context, kubeClient kubernetes.Interface, reason string) error {
	apply := func(event *apiv1.Event) {
		if event.Reason == reason {
			gpm.fsCache.ApplyWebsocketEvent(event)
		}
	}
	var wg wait.Group
	for _, informer := range utils.GetInformerEventChecker(kubeClient, reason) {
		indexed, ok := informer.(k8sCache.SharedIndexInformer)
		if !ok {
			return fmt.Errorf("expected an indexed informer for %s, got %T", reason, informer)
		}
		events := k8sCache.NewTypedSharedIndexInformer[*apiv1.Event](indexed)
		_, err := events.AddTypedEventHandler(k8sCache.TypedResourceEventHandlerFuncs[*apiv1.Event]{
			AddFunc:    apply,
			UpdateFunc: func(_, event *apiv1.Event) { apply(event) },
		})
		if err != nil {
			return err
		}
		wg.StartWithChannel(ctx.Done(), informer.Run)
	}
	wg.Wait()
	return nil
}

func (gpm *GenericPoolManager) DumpDebugInfo(ctx context.Context) error {
	return gpm.fsCache.DumpDebugInfo(ctx)
}
