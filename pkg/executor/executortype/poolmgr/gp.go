// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dchest/uniuri"
	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	apiv1 "k8s.io/api/core/v1"
	k8s_err "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	k8sTypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
	"sigs.k8s.io/controller-runtime/pkg/client"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/fscache"
	executorUtil "github.com/fission/fission/pkg/executor/util"
	fetcherConfig "github.com/fission/fission/pkg/fetcher/config"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/svcinfo"
	"github.com/fission/fission/pkg/utils"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

type (
	// GenericPool represents a generic environment pool
	GenericPool struct {
		logger                 logr.Logger
		lock                   sync.Mutex
		envMu                  sync.RWMutex
		env                    *fv1.Environment
		deployment             *appsv1.Deployment            // kubernetes deployment
		fnNamespace            string                        // namespace to keep our resources
		podReadyTimeout        time.Duration                 // timeout for generic pods to become ready
		fsCache                *fscache.FunctionServiceCache // cache funcSvc's by function, address and podname
		useSvc                 bool                          // create k8s service for specialized pods
		useIstio               bool
		runtimeImagePullPolicy apiv1.PullPolicy // pull policy for generic pool to created env deployment
		kubernetesClient       kubernetes.Interface
		metricsClient          metricsclient.Interface
		fissionClient          versioned.Interface
		fetcherConfig          *fetcherConfig.Config
		cancelPoolCtx          context.CancelFunc
		// crClient is the executor Manager's cache-backed client; choosePod reads
		// warm pods from it (replacing the per-pool readyPod informer's lister).
		crClient              client.Client
		readyWriter           executorUtil.ReadyWriter
		readyPodQueue         *readyPodQueue
		poolInstanceID        string // small random string to uniquify pod names
		instanceID            string // poolmgr instance id
		podSpecPatch          *apiv1.PodSpec
		enableOwnerReferences bool
		// oci marks this as a per-image image-volume pool (RFC-0001 Path B):
		// its pods mount the package image read-only at the fetcher's store
		// path (<sharedMountPath>/deployarchive). nil for plain pools.
		oci *fv1.OCIArchive
		// ociFetcherVariant selects the fetcher-retained Path B variant
		// (RFC-0012 "B-fetcher"): the fetcher sidecar stays in the pod to
		// materialize Secrets/ConfigMaps and drive the load; its
		// exists-early-exit makes the fetch a no-op against the image mount.
		// false = "B-direct" (no fetcher; load-only specialize).
		ociFetcherVariant bool
		// ociImageHash is ociPoolHash(oci): keys the pool, labels its
		// pods, and suffixes the deployment name. Empty for plain pools.
		ociImageHash string
		// lastActive (unix nanos) is the pool's activity clock for the
		// per-image idle reaper (RFC-0012): stored at creation and on every
		// GET_POOL. Atomic so the reap pass can read it lock-free.
		lastActive atomic.Int64
	}
)

// podReadyTimeoutFromEnv parses POD_READY_TIMEOUT, defaulting to 300s on a
// missing or unparsable value. Called once by MakeGenericPoolManager rather
// than on every pool creation.
func podReadyTimeoutFromEnv(logger logr.Logger) time.Duration {
	podReadyTimeoutStr := os.Getenv("POD_READY_TIMEOUT")
	podReadyTimeout, err := time.ParseDuration(podReadyTimeoutStr)
	if err != nil {
		podReadyTimeout = 300 * time.Second
		logger.Error(err, "failed to parse pod ready timeout duration from 'POD_READY_TIMEOUT' - set to the default value",
			"value", podReadyTimeoutStr,
			"default", podReadyTimeout)
	}
	return podReadyTimeout
}

// MakeGenericPool returns an instance of GenericPool
func MakeGenericPool(
	logger logr.Logger,
	fissionClient versioned.Interface,
	kubernetesClient kubernetes.Interface,
	metricsClient metricsclient.Interface,
	env *fv1.Environment,
	fnNamespace string,
	fsCache *fscache.FunctionServiceCache,
	fetcherConfig *fetcherConfig.Config,
	instanceID string,
	enableIstio bool,
	podSpecPatch *apiv1.PodSpec,
	crClient client.Client,
	oci *ociPoolSpec,
	podReadyTimeout time.Duration) *GenericPool {

	gpLogger := logger.WithName("generic_pool")

	gpLogger.Info("creating pool", "environment", env)

	// TODO: in general we need to provide the user a way to configure pools.  Initial
	// replicas, autoscaling params, various timeouts, etc.
	gp := &GenericPool{
		logger:                gpLogger,
		env:                   env,
		fissionClient:         fissionClient,
		kubernetesClient:      kubernetesClient,
		metricsClient:         metricsClient,
		fnNamespace:           fnNamespace,
		podReadyTimeout:       podReadyTimeout,
		fsCache:               fsCache,
		fetcherConfig:         fetcherConfig,
		useSvc:                false,       // defaults off -- svc takes a second or more to become routable, slowing cold start
		useIstio:              enableIstio, // defaults off -- istio integration requires pod relabeling and it takes a second or more to become routable, slowing cold start
		crClient:              crClient,
		readyPodQueue:         newReadyPodQueue("readyPodQueue"),
		poolInstanceID:        uniuri.NewLen(8),
		instanceID:            instanceID,
		podSpecPatch:          podSpecPatch,
		enableOwnerReferences: utils.IsOwnerReferencesEnabled(),
		lock:                  sync.Mutex{},
	}
	if oci != nil {
		gp.oci = oci.archive
		gp.ociFetcherVariant = oci.fetcherVariant
		gp.ociImageHash = ociPoolHash(oci)
	}
	gp.lastActive.Store(time.Now().UnixNano())

	gp.runtimeImagePullPolicy = utils.GetImagePullPolicy(os.Getenv("RUNTIME_IMAGE_PULL_POLICY"))

	return gp
}

// poolSnapshot pins one immutable environment from label selection through
// specialization and cache publication. Readers never wait on a Kubernetes
// call under the deployment lifecycle lock.
type poolSnapshot struct {
	*GenericPool
	environment *fv1.Environment
}

func (gp *GenericPool) snapshot() poolSnapshot {
	gp.envMu.RLock()
	defer gp.envMu.RUnlock()
	return poolSnapshot{GenericPool: gp, environment: gp.env}
}

func (gp *GenericPool) setup(ctx context.Context) error {
	// create the pool
	env := gp.snapshot().environment
	err := gp.createPoolDeployment(ctx, env)
	if err != nil {
		return err
	}
	// Warm pods of this pool are fed into gp.readyPodQueue by the executor's
	// Pod reconciler (see reconciler.go); choosePod consumes from it.
	// updateCPUUtilizationSvc runs for the lifetime of the pool, so it gets a
	// context tied to the pool (cancelled in destroy) rather than the
	// request-scoped ctx, which would cancel once the triggering request ends.
	poolCtx, cancel := context.WithCancel(context.Background())
	gp.cancelPoolCtx = cancel
	go gp.updateCPUUtilizationSvc(poolCtx, env.UID)
	return nil
}

func (gp poolSnapshot) getFuncSvc(ctx context.Context, fn *fv1.Function, reserved bool) (*fscache.FuncSvc, error) {
	logger := otelUtils.LoggerWithTraceID(ctx, gp.logger).WithValues("function", fn.Name, "namespace", fn.Namespace,
		"env", fn.Spec.Environment.Name, "envNamespace", fn.Spec.Environment.Namespace)

	logger.Info("choosing pod from pool")
	funcLabels := gp.labelsForFunction(&fn.ObjectMeta)

	if gp.useIstio {
		// Istio only allows accessing pod through k8s service, and requests come to
		// service are not always being routed to the same pod. For example:

		// If there is only one pod (podA) behind the service svcX.

		// svcX -> podA

		// All requests (specialize request & function access requests)
		// will be routed to podA without any problem.

		// If podA and podB are behind svcX.

		// svcX -> podA (specialized)
		//      -> podB (non-specialized)

		// The specialize request may be routed to podA and the function access
		// requests may go to podB. In this case, the function cannot be served
		// properly.

		// To prevent such problem, we need to delete old versions function pods
		// and make sure that there is only one pod behind the service

		sel := map[string]string{
			fv1.FUNCTION_NAME: fn.Name,
			fv1.FUNCTION_UID:  string(fn.UID),
		}
		podList, err := gp.kubernetesClient.CoreV1().Pods(gp.fnNamespace).List(ctx, metav1.ListOptions{
			LabelSelector: labels.Set(sel).AsSelector().String(),
		})
		if err != nil {
			return nil, err
		}

		// If the target changed, a new claim must start with a fresh
		// list. Continuing would leave two pods behind the Istio Service.
		for i := range podList.Items {
			pod := &podList.Items[i]
			if err := gp.deletePoolPod(ctx, pod.Name, pod.UID); err != nil {
				return nil, fmt.Errorf("retire Istio target %s: %w", pod.Name, err)
			}
		}
	}

	// The relabel carries the function-generation label (RFC-0002) on top of
	// funcLabels; list/selection paths (RefreshFuncPods, the legacy
	// useSvc/istio selectors below) keep the generation-agnostic funcLabels.
	key, pod, err := gp.choosePod(ctx, gp.specializedPodLabels(&fn.ObjectMeta))
	if err != nil {
		// Transient executor errors (ChoosePodFailed, specialize timeout,
		// etc.) are NOT written to Function.Status.Conditions: getFuncSvc
		// runs on the cold-start hot path and may see many transient
		// failures in quick succession. Status flapping there is noisy
		// and not useful — those signals belong in logs / metrics
		// (already covered by metrics.RecordColdStartError). Status only
		// transitions on durable state (specialized successfully, or
		// the buildermgr reporting a permanent PackageBuildFailed).
		return nil, err
	}
	gp.readyPodQueue.Done(key)
	// NOTE: we don't write EnvironmentConditionReady here. Status
	// updates would bump env.ResourceVersion, which the buildermgr
	// uses to compose the builder service hostname (see
	// pkg/buildermgr/common.go.buildPackage) — racing the RV bump
	// against an in-flight source-archive build manifests as
	// "no such host" DNS errors. Decoupling that name from RV is
	// follow-up work.
	revision, revisionErr := configRevision(ctx, gp.crClient, fn.Namespace, &fn.Spec)
	if revisionErr != nil {
		// A failed cache read must not prevent a direct fetch. Mark the pod
		// unverifiable so a subsequent executor cannot adopt it.
		revision = "unknown"
		logger.Error(revisionErr, "cannot record configuration revision", "pod", pod.Name)
	}
	err = gp.specializePod(ctx, pod, fn)
	if err != nil {
		gp.scheduleDeletePod(ctx, pod.Name, pod.UID)
		return nil, err
	}
	logger.Info("specialized pod", "pod", pod.Name, "podNamespace", pod.Namespace, "podIP", pod.Status.PodIP)

	var svcHost string
	if gp.useSvc && !gp.useIstio {
		svcName := fmt.Sprintf("svc-%s", fn.Name)
		if len(fn.UID) > 0 {
			svcName = fmt.Sprintf("%s-%v", svcName, fn.UID)
		}

		svc, err := gp.createSvc(ctx, svcName, funcLabels)
		if err != nil {
			gp.scheduleDeletePod(ctx, pod.Name, pod.UID)
			return nil, err
		}
		if svc.Name != svcName {
			gp.scheduleDeletePod(ctx, pod.Name, pod.UID)
			return nil, fmt.Errorf("sanity check failed for svc %s", svc.Name)
		}

		// the fission router isn't in the same namespace, so return a
		// namespace-qualified hostname
		svcHost = fmt.Sprintf("%v.%v:%d", svcName, gp.fnNamespace, svcinfo.PortEnvRuntime)
	} else if gp.useIstio {
		svc := utils.GetFunctionIstioServiceName(fn.Name, fn.Namespace)
		svcHost = fmt.Sprintf("%v.%v:%d", svc, gp.fnNamespace, svcinfo.PortEnvRuntime)
	} else {
		svcHost = podRuntimeAddress(pod.Status.PodIP)
	}

	otelUtils.SpanTrackEvent(ctx, "addFunctionLabel", otelUtils.GetAttributesForPod(pod)...)

	// kubeObjRefs is built from the pre-patch pod: the svc-host/served patch below
	// runs asynchronously. IsValid checks the stable pod UID because the
	// patch changes the resource version.
	kubeObjRefs := []apiv1.ObjectReference{
		{
			Kind:            "pod",
			Name:            pod.Name,
			APIVersion:      pod.APIVersion,
			Namespace:       pod.Namespace,
			ResourceVersion: pod.ResourceVersion,
			UID:             pod.UID,
		},
	}
	cpuLimit := podCPUThreshold(pod)
	logger.V(1).Info("cpuLimit set to", "cpulimit", cpuLimit)

	m := fn.ObjectMeta // only cache necessary part
	fsvc := &fscache.FuncSvc{
		Name:              pod.Name,
		Function:          &m,
		Environment:       gp.environment,
		Address:           svcHost,
		KubernetesObjects: kubeObjRefs,
		Executor:          fv1.ExecutorTypePoolmgr,
		CPULimit:          cpuLimit,
		Ctime:             time.Now(),
		Atime:             time.Now(),
	}

	gp.fsCache.PodToFsvc.Store(pod.GetObjectMeta().GetName(), fsvc)
	if reserved {
		gp.fsCache.AddFunc(ctx, *fsvc, fn.GetRequestPerPod(), fn.GetRetainPods())
	} else {
		gp.fsCache.AddUnreservedFunc(ctx, *fsvc, fn.GetRequestPerPod(), fn.GetRetainPods())
	}

	logger.Info("added function service",
		"pod", pod.Name,
		"podNamespace", pod.Namespace,
		"serviceHost", svcHost,
		"podIP", pod.Status.PodIP)

	otelUtils.SpanTrackEvent(ctx, "getFuncSvcComplete", fscache.GetAttributesForFuncSvc(fsvc)...)

	// The address handed to the router (svcHost) and the cached fsvc are complete,
	// so the two best-effort writes below are moved OFF the cold-start path —
	// synchronously they added ~20-50ms to every first cold start of a (function,
	// generation). runDetached runs each past the (about-to-be-cancelled) RPC ctx
	// on a deadline-bounded context, with a panic guard.
	ref, fnRV := kubeObjRefs[0], fn.ResourceVersion
	exclusive := gp.environment.Spec.AllowedFunctionsPerContainer != fv1.AllowedFunctionsPerContainerInfinite

	// (1) Publish the address for adoption and admit the specialized pod
	// into EndpointSlices. The first request uses the RPC response directly.
	gp.runDetached(ctx, "patch svc-host/served label on pod "+ref.Name, func(dctx context.Context) {
		if err := gp.publishPod(dctx, ref, svcHost, fnRV, revision, exclusive); err != nil {
			gp.logger.Error(err, "error publishing pod", "pod", ref.Name, "ns", ref.Namespace)
		}
	})

	// (2) Mark the function Ready: a best-effort status condition that nothing in
	// the request path or the returned fsvc reads. Hand the goroutine its own deep
	// copy of fn — the caller's *fn is read-only today, but copying keeps this
	// detached read off the shared object (symmetric with the scalars captured above).
	fnReady := fn.DeepCopy()
	gp.runDetached(ctx, "set function ready", func(dctx context.Context) {
		gp.readyWriter.Set(dctx, gp.logger, gp.fissionClient, gp.crClient, fnReady, "function is serving via specialized pod "+ref.Name)
	})
	return fsvc, nil
}

// podRuntimeAddress uses the same host:port format as the router's
// EndpointSlice index, including brackets around IPv6 literals.
func podRuntimeAddress(ip string) string {
	return net.JoinHostPort(ip, strconv.Itoa(svcinfo.PortEnvRuntime))
}

// publishPod guards every attempt with the claimed UID. Exclusive pods
// must still have the pending annotation. The API checks and removes it
// atomically, so even a retry after a lost response cannot reverse a drain.
// Unrelated updates (including kubelet status) leave these checks intact.
func (gp *GenericPool) publishPod(ctx context.Context, ref apiv1.ObjectReference, svcHost, fnRV, revision string, exclusive bool) error {
	var patch []byte
	var err error
	kind := k8sTypes.JSONPatchType
	if exclusive {
		pending := "/metadata/annotations/" + strings.ReplaceAll(fv1.SERVE_PENDING_ANNOTATION, "/", "~1")
		served := "/metadata/labels/" + strings.ReplaceAll(fv1.SERVED_LABEL, "/", "~1")
		patch, err = json.Marshal([]map[string]string{
			{"op": "test", "path": "/metadata/uid", "value": string(ref.UID)},
			{"op": "test", "path": pending, "value": "true"},
			{"op": "remove", "path": pending},
			{"op": "add", "path": "/metadata/annotations/" + fv1.ANNOTATION_SVC_HOST, "value": svcHost},
			{"op": "add", "path": "/metadata/annotations/" + fv1.FUNCTION_RESOURCE_VERSION, "value": fnRV},
			{"op": "add", "path": "/metadata/annotations/" + strings.ReplaceAll(configRevisionAnnotation, "/", "~1"), "value": revision},
			{"op": "add", "path": served, "value": fv1.SERVED_VALUE},
		})
	} else {
		// Shared pods skip the exclusive claim and idle drain. Their
		// annotation map can be absent, so merge instead of adding keys.
		kind = k8sTypes.StrategicMergePatchType
		patch, err = json.Marshal(map[string]any{"metadata": map[string]any{
			"uid":         ref.UID,
			"annotations": map[string]string{fv1.ANNOTATION_SVC_HOST: svcHost, fv1.FUNCTION_RESOURCE_VERSION: fnRV},
			"labels":      map[string]string{fv1.SERVED_LABEL: fv1.SERVED_VALUE},
		}})
	}
	if err != nil {
		return err
	}
	return retry.OnError(retry.DefaultBackoff, func(err error) bool {
		return !k8s_err.IsNotFound(err) && !k8s_err.IsInvalid(err)
	}, func() error {
		_, err := gp.kubernetesClient.CoreV1().Pods(ref.Namespace).Patch(ctx, ref.Name, kind, patch, metav1.PatchOptions{})
		return err
	})
}

// detachedWriteTimeout bounds a best-effort post-specialization write started by
// runDetached. The original synchronous calls inherited the specialization
// deadline (~130s); the detached copies need their own so a hung apiserver under
// a cold-start storm cannot leak goroutines/connections without bound.
const detachedWriteTimeout = 30 * time.Second

// runDetached runs a best-effort write that must outlive the request that
// triggered it (the caller's RPC ctx is cancelled the moment getFuncSvc
// returns). The context is detached from cancellation but kept on a deadline
// (detachedWriteTimeout), and a recover guards the bare goroutine — unlike the
// previous synchronous calls there is no net/http handler recover here, so an
// unguarded panic would take down the whole executor.
func (gp *GenericPool) runDetached(ctx context.Context, op string, fn func(context.Context)) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				gp.logger.Error(fmt.Errorf("panic: %v", r), "recovered panic in detached operation", "op", op)
			}
		}()
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachedWriteTimeout)
		defer cancel()
		fn(dctx)
	}()
}

// destroys the pool -- the deployment, replicaset and pods
func (gp *GenericPool) destroy(ctx context.Context) error {
	gp.lock.Lock()
	defer gp.lock.Unlock()
	gp.readyPodQueue.ShutDown()
	if gp.cancelPoolCtx != nil {
		gp.cancelPoolCtx()
	}

	deletePropagation := metav1.DeletePropagationBackground
	delOpt := metav1.DeleteOptions{
		PropagationPolicy: &deletePropagation,
	}

	// A delayed cleanup must not delete a replacement with the same name.
	if gp.deployment.UID != "" {
		delOpt.Preconditions = &metav1.Preconditions{UID: &gp.deployment.UID}
	}

	err := gp.kubernetesClient.AppsV1().
		Deployments(gp.fnNamespace).Delete(ctx, gp.deployment.Name, delOpt)
	if err != nil {
		if k8s_err.IsNotFound(err) {
			// Already gone (e.g. namespace teardown raced us) — destroy is
			// idempotent, nothing left to do.
			gp.logger.V(1).Info("deployment already deleted",
				"deployment_name", gp.deployment.Name,
				"deployment_namespace", gp.fnNamespace)
			return nil
		}
		gp.logger.Error(err, "error destroying deployment", "deployment_name", gp.deployment.Name,
			"deployment_namespace", gp.fnNamespace)
		return err
	}
	return nil
}
