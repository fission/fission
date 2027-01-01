// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package idle consolidates the executor's idle-pod reaping. It replaces the
// three near-identical idleObjectReaper goroutines (poolmgr, newdeploy,
// container) with one leader-only Runnable that drives a per-executor-type
// Strategy. Each strategy ticks on its own interval; every strategy's reaps are
// bounded to maxConcurrentReaps (previously only poolmgr was bounded — a
// traffic drop could otherwise spawn one goroutine per idle deployment).
package idle

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	apiv1 "k8s.io/api/core/v1"
	k8sErrs "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sTypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/fscache"
	"github.com/fission/fission/pkg/executor/metrics"
	"github.com/fission/fission/pkg/executor/reaper"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/utils"
)

// maxConcurrentReaps bounds in-flight reaps per strategy: a traffic drop can
// leave thousands of function services idle at once, and one reap goroutine
// each would spike goroutines and hammer the API server.
const maxConcurrentReaps = 10

// idleListAge is the coarse pre-filter the cache applies before a strategy's
// per-function idle threshold is evaluated.
const idleListAge = 5 * time.Second

// Strategy is one executor type's idle-reaping behaviour.
type Strategy interface {
	// Name identifies the strategy in logs.
	Name() string
	// ExecutorType is the executor type whose function services this strategy
	// reaps; the Reaper filters candidates to this type.
	ExecutorType() fv1.ExecutorType
	// Interval is how often this strategy runs.
	Interval() time.Duration
	// ListIdle returns the candidate function services (those idle past the
	// coarse cache pre-filter).
	ListIdle() ([]*fscache.FuncSvc, error)
	// Prepare runs once when ListIdle finds a matching candidate. Returning an
	// error skips the whole tick — used when an incomplete environment list
	// could otherwise reap live objects.
	Prepare(ctx context.Context) error
	// Reap evaluates one candidate (already filtered to ExecutorType) and
	// performs the idle action if it is past its per-function idle threshold and
	// not otherwise skipped (websocket, Infinite, deleted function, ...).
	Reap(ctx context.Context, fsvc *fscache.FuncSvc) error
}

// Reaper periodically reaps idle function services across all strategies.
type Reaper struct {
	logger     logr.Logger
	strategies []Strategy
}

// NewReaper builds a reaper over the given strategies.
func NewReaper(logger logr.Logger, strategies ...Strategy) *Reaper {
	return &Reaper{logger: logger.WithName("idle_reaper"), strategies: strategies}
}

// Start launches one ticker per strategy and blocks until ctx is cancelled
// (leadership loss or shutdown); run it under an errgroup via a closure.
func (r *Reaper) Start(ctx context.Context) {
	var wg sync.WaitGroup
	for _, s := range r.strategies {
		wg.Go(func() {
			r.logger.Info("starting idle reaper", "strategy", s.Name(), "interval", s.Interval())
			wait.UntilWithContext(ctx, func(ctx context.Context) { r.reapOnce(ctx, s) }, s.Interval())
		})
	}
	wg.Wait()
}

func (r *Reaper) reapOnce(ctx context.Context, s Strategy) {
	funcSvcs, err := s.ListIdle()
	if err != nil {
		metrics.RecordIdleReapError(ctx, s.ExecutorType(), metrics.ReapStageList)
		r.logger.Error(err, "error listing idle function services", "strategy", s.Name())
		return
	}

	// The cache can be empty or contain only another executor type.
	// Avoid listing resources across all namespaces on those ticks.
	if !slices.ContainsFunc(funcSvcs, func(svc *fscache.FuncSvc) bool {
		return svc.Executor == s.ExecutorType()
	}) {
		return
	}

	// A long run of empty ticks must not pin a previous pass's namespace
	// snapshots. Release them after all workers finish, even on partial setup.
	if pass, ok := s.(interface{ releaseSnapshot() }); ok {
		defer pass.releaseSnapshot()
	}
	if err := s.Prepare(ctx); err != nil {
		// Counted, not just logged: a Prepare failure skips the WHOLE pass, so
		// nothing is reaped and no lag is sampled. Without this the likeliest
		// way for reaping to stop dead looks exactly like a quiet cluster.
		metrics.RecordIdleReapError(ctx, s.ExecutorType(), metrics.ReapStagePrepare)
		r.logger.Error(err, "skipping idle reaper pass", "strategy", s.Name())
		return
	}

	sem := make(chan struct{}, maxConcurrentReaps)
	var wg sync.WaitGroup
	for i := range funcSvcs {
		fsvc := funcSvcs[i]
		if fsvc.Executor != s.ExecutorType() {
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := s.Reap(ctx, fsvc); err != nil {
				metrics.RecordIdleReapError(ctx, s.ExecutorType(), metrics.ReapStageReap)
				r.logger.Error(err, "error reaping idle function service", "strategy", s.Name(), "function", fsvc.Function.Name)
			}
		})
	}
	wg.Wait()
}

// idleThreshold returns the per-function idle reap duration: the function's
// IdleTimeout if set, otherwise the strategy default.
func idleThreshold(fn *fv1.Function, def time.Duration) time.Duration {
	if fn != nil && fn.Spec.IdleTimeout != nil {
		return time.Duration(*fn.Spec.IdleTimeout) * time.Second
	}
	return def
}

// reapLag is how long a function service sat past its idle deadline before the
// reaper acted: idleFor is the age of its last access, threshold the idle
// timeout that made it eligible.
//
// Callers pass the SAME idleFor they tested against the threshold rather than
// re-reading the clock; a request landing mid-reap moves Atime forward, and a
// second time.Since would then yield a negative lag.
func reapLag(idleFor, threshold time.Duration) float64 {
	return (idleFor - threshold).Seconds()
}

// listEnvUIDs returns the set of Environment UIDs across the Fission resource
// namespaces, used to detect function services whose environment was deleted.
func listEnvUIDs(ctx context.Context, fissionClient versioned.Interface) (map[k8sTypes.UID]struct{}, error) {
	envUIDs := make(map[k8sTypes.UID]struct{})
	for _, namespace := range utils.DefaultNSResolver().FissionResourceNamespaces() {
		envs, err := fissionClient.CoreV1().Environments(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		for _, env := range envs.Items {
			envUIDs[env.UID] = struct{}{}
		}
	}
	return envUIDs, nil
}

// listFunctionsByUID returns all functions across the Fission resource
// namespaces keyed by UID.
func listFunctionsByUID(ctx context.Context, fissionClient versioned.Interface) (map[k8sTypes.UID]fv1.Function, error) {
	fnByUID := make(map[k8sTypes.UID]fv1.Function)
	for _, namespace := range utils.DefaultNSResolver().FissionResourceNamespaces() {
		fns, err := fissionClient.CoreV1().Functions(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		for i := range fns.Items {
			fnByUID[fns.Items[i].UID] = fns.Items[i]
		}
	}
	return fnByUID, nil
}

func getDeploymentObj(kubeobjs []apiv1.ObjectReference) *apiv1.ObjectReference {
	for i := range kubeobjs {
		if kubeobjs[i].Kind == "Deployment" || kubeobjs[i].Kind == "deployment" {
			return &kubeobjs[i]
		}
	}
	return nil
}

func scaleDeploymentToMinScale(ctx context.Context, logger logr.Logger, kubeClient kubernetes.Interface, namespace, name, resourceVersion string, replicas int32) error {
	logger.Info("scaling down idle deployment", "deployment", name, "namespace", namespace, "replicas", replicas)
	_, err := kubeClient.AppsV1().Deployments(namespace).UpdateScale(ctx, name, &autoscalingv1.Scale{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, ResourceVersion: resourceVersion},
		Spec:       autoscalingv1.ScaleSpec{Replicas: replicas},
	}, metav1.UpdateOptions{})
	return err
}

// PoolDeleteStrategy reaps poolmgr function services by deleting their idle
// pods (the generic-pool warm-pod path). It skips function services with an
// active websocket connection or an environment configured for an infinite
// number of functions per container.
type PoolDeleteStrategy struct {
	logger        logr.Logger
	fissionClient versioned.Interface
	fsCache       *fscache.FunctionServiceCache
	kubeClient    kubernetes.Interface
	reapTime      time.Duration
	interval      time.Duration

	// drainBeforeDelete enables the RFC-0002 two-step reap: remove the
	// fission.io/served label first (the pod leaves its function Service's
	// EndpointSlices, so every router stops admitting it within watch
	// latency), then delete after a drain grace. Gated on the executor's
	// function-Services flag — without slices there is nothing to drain from.
	drainBeforeDelete bool

	// retained reports whether a live FunctionAlias still references a
	// (function UID, generation) pin (RFC-0025 versionretain.View.Retained),
	// forwarded to ListOldForPool so a non-latest generation an alias points
	// at is not drained just because a newer generation exists. nil keeps the
	// pre-RFC-0025 behaviour (every non-latest generation drains).
	retained func(uid k8sTypes.UID, gen int64) bool

	// Per-tick state populated by Prepare. Ticks for a strategy never overlap
	// (wait.UntilWithContext), and Reap goroutines only read these maps.
	envUIDs map[k8sTypes.UID]struct{}
	fnByUID map[k8sTypes.UID]fv1.Function

	// provisionedPods is the set of "<namespace>/<name>" keys for pods carrying
	// the fission.io/provisioned label, refreshed on every Prepare.
	provisionedPods map[string]struct{}
}

func NewPoolDeleteStrategy(logger logr.Logger, fissionClient versioned.Interface, fsCache *fscache.FunctionServiceCache, kubeClient kubernetes.Interface, reapTime, interval time.Duration, drainBeforeDelete bool, retained func(uid k8sTypes.UID, gen int64) bool) *PoolDeleteStrategy {
	return &PoolDeleteStrategy{
		logger:            logger,
		fissionClient:     fissionClient,
		fsCache:           fsCache,
		kubeClient:        kubeClient,
		reapTime:          reapTime,
		interval:          interval,
		drainBeforeDelete: drainBeforeDelete,
		retained:          retained,
	}
}

func (s *PoolDeleteStrategy) Name() string                   { return string(fv1.ExecutorTypePoolmgr) }
func (s *PoolDeleteStrategy) ExecutorType() fv1.ExecutorType { return fv1.ExecutorTypePoolmgr }
func (s *PoolDeleteStrategy) Interval() time.Duration        { return s.interval }

func (s *PoolDeleteStrategy) ListIdle() ([]*fscache.FuncSvc, error) {
	return s.fsCache.ListOldForPool(idleListAge, s.retained)
}

func (s *PoolDeleteStrategy) releaseSnapshot() {
	s.envUIDs, s.fnByUID, s.provisionedPods = nil, nil, nil
}

func (s *PoolDeleteStrategy) Prepare(ctx context.Context) error {
	envUIDs, err := listEnvUIDs(ctx, s.fissionClient)
	if err != nil {
		return err
	}
	fnByUID, err := listFunctionsByUID(ctx, s.fissionClient)
	if err != nil {
		return err
	}
	s.envUIDs, s.fnByUID = envUIDs, fnByUID
	s.provisionedPods, err = listProvisionedPodKeys(ctx, s.kubeClient)
	if err != nil {
		return err
	}
	return nil
}

// listProvisionedPodKeys returns the set of "<namespace>/<name>" keys for
// pods carrying the fission.io/provisioned label.
func listProvisionedPodKeys(ctx context.Context, kubeClient kubernetes.Interface) (map[string]struct{}, error) {
	result := make(map[string]struct{})
	for _, namespace := range utils.DefaultNSResolver().FunctionNamespaces() {
		pods, err := kubeClient.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: fmt.Sprintf("%s=%s", fv1.PROVISIONED_LABEL, fv1.PROVISIONED_VALUE),
		})
		if err != nil {
			return nil, err
		}
		for _, pod := range pods.Items {
			result[pod.Namespace+"/"+pod.Name] = struct{}{}
		}
	}
	return result, nil
}

func podKeyFromFsvc(fsvc *fscache.FuncSvc) string {
	for _, obj := range fsvc.KubernetesObjects {
		if strings.EqualFold(obj.Kind, "Pod") {
			return obj.Namespace + "/" + obj.Name
		}
	}
	return ""
}

func (s *PoolDeleteStrategy) Reap(ctx context.Context, fsvc *fscache.FuncSvc) error {
	if s.fsCache.HasWebsocket(fsvc) {
		return nil
	}
	// Skip provisioned pods — the provisioner (RFC-0026) is actively
	// maintaining them. The provisioner clears fission.io/provisioned
	// before letting the reaper retire them (target drop, window close,
	// generation bump, spec deletion). Per-pod-label check: only pods
	// carrying fission.io/provisioned=true are exempt, so overflow pods
	// (target drop, window close) are reaped normally.
	if _, provisioned := s.provisionedPods[podKeyFromFsvc(fsvc)]; provisioned {
		return nil
	}
	// For a function whose environment no longer exists, reap the idle pod as
	// usual but log to notify the user.
	if _, ok := s.envUIDs[fsvc.Environment.UID]; !ok {
		s.logger.Error(nil, "function environment no longer exists", "environment", fsvc.Environment.Name, "function", fsvc.Name)
	}
	if fsvc.Environment.Spec.AllowedFunctionsPerContainer == fv1.AllowedFunctionsPerContainerInfinite {
		return nil
	}

	reapTime := s.reapTime
	if fn, ok := s.fnByUID[fsvc.Function.UID]; ok {
		reapTime = idleThreshold(&fn, s.reapTime)
	}
	idleFor := time.Since(fsvc.Atime)
	if idleFor < reapTime {
		return nil
	}

	deleted, err := s.fsCache.DeleteOldPoolCache(ctx, fsvc, reapTime)
	if err != nil {
		return err
	}
	if deleted {
		// Gated on deleted: DeleteOldPoolCache re-reads the clock and returns
		// false when a request moved Atime past the threshold between the check
		// above and the delete, which is a reap that did not happen.
		metrics.RecordIdleReap(ctx, s.ExecutorType(), reapLag(idleFor, reapTime))
		if s.drainBeforeDelete {
			s.drainThenDelete(ctx, fsvc)
			return nil
		}
		for i := range fsvc.KubernetesObjects {
			s.logger.Info(
				"release idle function resources",
				"function", fsvc.Function.Name,
				"address", fsvc.Address,
				"executor", string(fsvc.Executor),
				"pod", fsvc.Name,
			)
			reaper.CleanupKubeObject(ctx, s.logger, s.kubeClient, &fsvc.KubernetesObjects[i])
			time.Sleep(50 * time.Millisecond)
		}
	}
	return nil
}

// drainGraceCap bounds the drain grace so functions with very long timeouts
// don't pin reaped pods for that long (RFC-0002 open question resolved: cap).
const (
	drainGraceMin = 30 * time.Second
	drainGraceCap = 5 * time.Minute
)

// drainThenDelete is the RFC-0002 two-step reap: unlabel now (the pod drops
// out of its function Service's EndpointSlices, and routers stop admitting it
// within watch latency), delete after a grace long enough for in-flight
// requests to finish. The delayed delete is detached (fire-and-forget): if the
// executor restarts before it fires, the orphaned pod is re-adopted into the
// fsCache by the adopt pass and reaped again on a later tick — self-healing,
// no leak.
func (s *PoolDeleteStrategy) drainThenDelete(ctx context.Context, fsvc *fscache.FuncSvc) {
	grace := drainGraceMin
	if fn, ok := s.fnByUID[fsvc.Function.UID]; ok {
		if t := time.Duration(fn.Spec.FunctionTimeout) * time.Second; t > grace {
			grace = t
		}
	}
	if grace > drainGraceCap {
		grace = drainGraceCap
	}

	// Strategic-merge null deletes the label; a no-op for pods that never
	// carried it.
	for i := range fsvc.KubernetesObjects {
		obj := fsvc.KubernetesObjects[i]
		if !strings.EqualFold(obj.Kind, "pod") {
			continue
		}
		// Revoke pending publication atomically with removing the label.
		// The API rejects a patch that would change the immutable UID.
		patch := fmt.Sprintf(`{"metadata":{"uid":%q,"annotations":{"%s":null},"labels":{"%s":null}}}`,
			obj.UID, fv1.SERVE_PENDING_ANNOTATION, fv1.SERVED_LABEL)
		_, err := s.kubeClient.CoreV1().Pods(obj.Namespace).Patch(ctx, obj.Name, k8sTypes.StrategicMergePatchType, []byte(patch), metav1.PatchOptions{})
		if err != nil && !k8sErrs.IsNotFound(err) {
			s.logger.Error(err, "error unlabeling idle pod for drain", "pod", obj.Name, "ns", obj.Namespace)
		}
	}
	s.logger.Info(
		"draining idle function resources before delete",
		"function", fsvc.Function.Name,
		"address", fsvc.Address,
		"pod", fsvc.Name,
		"grace", grace,
	)

	objs := fsvc.KubernetesObjects
	logger := s.logger
	kubeClient := s.kubeClient
	time.AfterFunc(grace, func() {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for i := range objs {
			logger.Info(
				"release drained idle function resources",
				"function", fsvc.Function.Name,
				"address", fsvc.Address,
				"pod", fsvc.Name,
			)
			// Bounded retry: the fsvc is already evicted from the cache, so
			// nothing in the running executor would ever retry a failed delete
			// — the unlabeled pod would leak until the next executor restart's
			// adopt pass. Three attempts ride out an apiserver blip.
			var derr error
			for attempt := range 3 {
				if attempt > 0 {
					time.Sleep(time.Duration(attempt) * 5 * time.Second)
				}
				if derr = reaper.DeleteKubeObject(dctx, kubeClient, &objs[i]); derr == nil {
					break
				}
				// A UID conflict means the original pod is already gone.
				if strings.EqualFold(objs[i].Kind, "pod") && objs[i].UID != "" && k8sErrs.IsConflict(derr) {
					derr = nil
					break
				}
			}
			if derr != nil {
				logger.Error(derr, "error deleting drained idle resource; pod leaks until the next executor restart",
					"type", objs[i].Kind, "name", objs[i].Name, "ns", objs[i].Namespace)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
}

// ScaleDownStrategy reaps newdeploy/container function services by scaling
// their deployment down to the function's MinScale. checkEnv mirrors the
// newdeploy behaviour of logging (and gating the tick on) the environment list;
// the container executor leaves it false.
type ScaleDownStrategy struct {
	logger        logr.Logger
	execType      fv1.ExecutorType
	fissionClient versioned.Interface
	fsCache       *fscache.FunctionServiceCache
	kubeClient    kubernetes.Interface
	reapTime      time.Duration
	interval      time.Duration
	checkEnv      bool

	envUIDs map[k8sTypes.UID]struct{} // per-tick, only when checkEnv
}

func NewScaleDownStrategy(logger logr.Logger, execType fv1.ExecutorType, fissionClient versioned.Interface, fsCache *fscache.FunctionServiceCache, kubeClient kubernetes.Interface, reapTime, interval time.Duration, checkEnv bool) *ScaleDownStrategy {
	return &ScaleDownStrategy{
		logger:        logger,
		execType:      execType,
		fissionClient: fissionClient,
		fsCache:       fsCache,
		kubeClient:    kubeClient,
		reapTime:      reapTime,
		interval:      interval,
		checkEnv:      checkEnv,
	}
}

func (s *ScaleDownStrategy) Name() string                   { return string(s.execType) }
func (s *ScaleDownStrategy) ExecutorType() fv1.ExecutorType { return s.execType }
func (s *ScaleDownStrategy) Interval() time.Duration        { return s.interval }

func (s *ScaleDownStrategy) ListIdle() ([]*fscache.FuncSvc, error) {
	return s.fsCache.ListOld(idleListAge)
}

func (s *ScaleDownStrategy) releaseSnapshot() {
	s.envUIDs = nil
}

func (s *ScaleDownStrategy) Prepare(ctx context.Context) error {
	if !s.checkEnv {
		return nil
	}
	envUIDs, err := listEnvUIDs(ctx, s.fissionClient)
	if err != nil {
		return err
	}
	s.envUIDs = envUIDs
	return nil
}

func (s *ScaleDownStrategy) Reap(ctx context.Context, fsvc *fscache.FuncSvc) error {
	fn, err := s.fissionClient.CoreV1().Functions(fsvc.Function.Namespace).Get(ctx, fsvc.Function.Name, metav1.GetOptions{})
	if err != nil {
		// The deploy managers handle the function delete event and clean up the
		// cache/objects themselves, so a missing function is not an error here.
		if k8sErrs.IsNotFound(err) {
			return nil
		}
		return err
	}

	if fn.UID != fsvc.Function.UID {
		// A newly created function may reuse the old name.
		return nil
	}
	if s.checkEnv {
		if _, ok := s.envUIDs[fsvc.Environment.UID]; !ok {
			s.logger.Info("function environment no longer exists", "environment", fsvc.Environment.Name, "function", fsvc.Name)
		}
	}

	threshold := idleThreshold(fn, s.reapTime)
	idleFor := time.Since(fsvc.Atime)
	if idleFor < threshold {
		return nil
	}

	deployObj := getDeploymentObj(fsvc.KubernetesObjects)
	if deployObj == nil {
		return fmt.Errorf("no deployment found in kubernetes objects for function %q", fsvc.Function.Name)
	}
	currentDeploy, err := s.kubeClient.AppsV1().Deployments(deployObj.Namespace).Get(ctx, deployObj.Name, metav1.GetOptions{})
	if err != nil {
		if k8sErrs.IsNotFound(err) {
			s.fsCache.InvalidateDeployment(fsvc)
		}
		return err
	}
	// The direct read can precede the informer update. Do not let stale
	// readiness validate a target that is already gone or scaled down.
	if currentDeploy.UID != deployObj.UID || currentDeploy.DeletionTimestamp != nil ||
		(currentDeploy.Spec.Replicas != nil && *currentDeploy.Spec.Replicas == 0) {
		s.fsCache.InvalidateDeployment(fsvc)
		return nil
	}
	minScale := int32(fn.Spec.InvokeStrategy.ExecutionStrategy.MinScale)
	if currentDeploy.Spec.Replicas != nil && *currentDeploy.Spec.Replicas <= minScale {
		return nil
	}
	var invalidate bool
	if minScale == 0 {
		finish := s.fsCache.BeginScaleToZero(fsvc, threshold)
		if finish == nil {
			return nil
		}
		defer func() { finish(invalidate) }()
	} else if !s.fsCache.StillIdle(fsvc, threshold) {
		return nil
	}
	// A concurrent update after the GET must win. Re-evaluate on the next
	// tick instead of retrying an obsolete scale decision.
	if err := scaleDeploymentToMinScale(ctx, s.logger, s.kubeClient, deployObj.Namespace, deployObj.Name, currentDeploy.ResourceVersion, minScale); err != nil {
		if k8sErrs.IsConflict(err) {
			return nil
		}
		// A timeout can follow a committed write. Force a fresh lookup
		// without recording an unconfirmed reap as a success.
		invalidate = true
		return err
	}
	invalidate = true
	metrics.RecordIdleReap(ctx, s.ExecutorType(), reapLag(idleFor, threshold))
	return nil
}
