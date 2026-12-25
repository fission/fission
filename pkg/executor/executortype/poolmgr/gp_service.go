// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	apiv1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	k8sTypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/metrics"
	executorUtil "github.com/fission/fission/pkg/executor/util"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/svcinfo"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/pkg/utils/loggerfactory"
	otelUtils "github.com/fission/fission/pkg/utils/otel"
)

// createSvc creates the legacy per-function ClusterIP Service used by the
// optional useSvc mode (selector-based, fronting the specialized pod).
func (gp *GenericPool) createSvc(ctx context.Context, name string, labels map[string]string) (*apiv1.Service, error) {
	otelUtils.SpanTrackEvent(ctx, "createSvc", otelUtils.MapToAttributes(map[string]string{
		"name": name,
	})...)
	service := apiv1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: labels,
		},
		Spec: apiv1.ServiceSpec{
			Type: apiv1.ServiceTypeClusterIP,
			Ports: []apiv1.ServicePort{
				{
					Protocol:   apiv1.ProtocolTCP,
					Port:       svcinfo.PortEnvRuntime,
					TargetPort: intstr.FromInt32(svcinfo.PortEnvRuntime),
				},
			},
			Selector: labels,
		},
	}
	svc, err := gp.kubernetesClient.CoreV1().Services(gp.fnNamespace).Create(ctx, &service, metav1.CreateOptions{})
	return svc, err
}

// functionServicesEnabled reads the RFC-0002 gate (ENABLE_FUNCTION_SERVICES,
// Helm executor.functionServices.enabled); unset or empty means off. An
// unparsable value also means off but is logged once: silently disabling one
// half of the data-plane cutover over a typo would be invisible otherwise
// (the router side hard-fails on a bad mode; the executor must keep running
// because the legacy path still serves).
func functionServicesEnabled() bool {
	raw := os.Getenv("ENABLE_FUNCTION_SERVICES")
	if raw == "" {
		return false
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		warnBadGateOnce.Do(func() {
			loggerfactory.GetLogger().WithName("poolmgr").Error(err,
				"unparsable ENABLE_FUNCTION_SERVICES; treating as false", "value", raw)
		})
		return false
	}
	return enabled
}

// warnBadGateOnce dedups the unparsable-gate warning (the gate is read on
// every ensure).
var warnBadGateOnce sync.Once

// functionServiceName returns the deterministic name of a function's headless
// Service (RFC-0002): fn-<name>-<uid8>, truncated to fit the 63-char Service
// name limit. uid8 is the first 8 hex chars of sha256(uid) so the name stays
// stable for the function's lifetime and unique across delete/recreate.
//
// A versioned Function (fv1.FUNCTION_VERSION label present, RFC-0025) gets
// its own Service, distinguishable from the unversioned one and from every
// other version's: fn-<name>-<uid8>-<versionSuffix>, where versionSuffix is
// the bounded tail from versionServiceSuffix. name is truncated as needed to
// keep the whole name within 63 chars regardless of how long that suffix is.
func functionServiceName(fn *fv1.Function) string {
	h := sha256.Sum256([]byte(fn.UID))
	uid8 := hex.EncodeToString(h[:])[:8]

	suffix := ""
	if v := fn.Labels[fv1.FUNCTION_VERSION]; v != "" {
		suffix = executorUtil.VersionSuffix(v)
	}

	// "fn-" + name + "-" + uid8 + suffix must fit in 63 chars: budget name
	// against everything else that's fixed-width (prefix, dash, uid8), then
	// let TruncateForSuffix reserve room for the version suffix on top.
	budget := 63 - len("fn-") - len("-") - len(uid8)
	name := executorUtil.TruncateForSuffix(fn.Name, budget, suffix)
	return fmt.Sprintf("fn-%s-%s%s", name, uid8, suffix)
}

// functionServiceSelector matches exactly the pods specialized for this
// function at its current generation that have completed specialization
// (RFC-0002): the fission.io/served gate keeps relabeled-but-unspecialized
// pods out of the EndpointSlices, and the generation label keeps
// stale-generation pods out after a function update.
//
// FUNCTION_VERSION is added when fn carries it: belt-and-braces alongside
// FUNCTION_GENERATION, which already uniquely maps to the version (see
// versioning.VersionedFunction's invariant) -- adding it too keeps the
// Service/pod selector self-describing without changing what it matches.
func functionServiceSelector(fn *fv1.Function) map[string]string {
	sel := map[string]string{
		fv1.FUNCTION_UID:        string(fn.UID),
		fv1.FUNCTION_GENERATION: strconv.FormatInt(fn.Generation, 10),
		fv1.SERVED_LABEL:        fv1.SERVED_VALUE,
	}
	copyVersionLabel(sel, fn.Labels)
	return sel
}

// ensureFunctionService idempotently creates (or updates the selector of) the
// function's headless Service in the pool namespace, so the built-in
// EndpointSlice controller publishes the function's specialized pods to the
// router's slice-fed endpoint index. Headless (clusterIP: None): the router
// dials pod IPs directly, and headless avoids kube-proxy programming rules on
// every node for per-function Services.
//
// Never called on the synchronous cold-start path — see
// ensureFunctionServiceAsync.
func (gpm *GenericPoolManager) ensureFunctionService(ctx context.Context, fn *fv1.Function) error {
	ns := gpm.nsResolver.GetFunctionNS(fn.Namespace)
	name := functionServiceName(fn)
	selector := functionServiceSelector(fn)

	labels := map[string]string{
		fv1.MANAGED_BY_LABEL:   fv1.MANAGED_BY_VALUE,
		fv1.EXECUTOR_TYPE:      string(fv1.ExecutorTypePoolmgr),
		fv1.FUNCTION_NAME:      fn.Name,
		fv1.FUNCTION_NAMESPACE: fn.Namespace,
		fv1.FUNCTION_UID:       string(fn.UID),
	}
	// Mirrored by the built-in EndpointSlice controller onto every slice
	// this Service owns, which is where fnKeyForSlice (endpointcache) reads
	// it back to key the router's per-version endpoint index entry.
	copyVersionLabel(labels, fn.Labels)

	desired := &apiv1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels:    labels,
			Annotations: map[string]string{
				fv1.EXECUTOR_INSTANCEID_LABEL: gpm.instanceID,
			},
		},
		Spec: apiv1.ServiceSpec{
			ClusterIP: apiv1.ClusterIPNone,
			Ports: []apiv1.ServicePort{
				{
					Protocol:   apiv1.ProtocolTCP,
					Port:       svcinfo.PortEnvRuntime,
					TargetPort: intstr.FromInt32(svcinfo.PortEnvRuntime),
				},
			},
			Selector: selector,
		},
	}
	// An owner reference enables cascade-delete on Function deletion, but k8s
	// forbids cross-namespace owner refs — when the pool namespace differs from
	// the function namespace (FISSION_FUNCTION_NAMESPACE installs), cleanup
	// falls to deleteFunctionService + the instanceID reaper instead.
	// NewControllerRef matches the construction every other Function-owned
	// resource uses (incl. BlockOwnerDeletion for foreground cascades).
	if utils.IsOwnerReferencesEnabled() && fn.Namespace == ns {
		desired.OwnerReferences = []metav1.OwnerReference{
			*metav1.NewControllerRef(fn, fv1.SchemeGroupVersion.WithKind("Function")),
		}
	}

	services := gpm.kubernetesClient.CoreV1().Services(ns)
	existing, err := services.Get(ctx, name, metav1.GetOptions{})
	if kerrors.IsNotFound(err) {
		_, err = services.Create(ctx, desired, metav1.CreateOptions{})
		if err == nil {
			metrics.RecordFunctionServiceEnsure(ctx, "created")
			return nil
		}
		if !kerrors.IsAlreadyExists(err) {
			return err
		}
		// The winner may have published an older generation.
		existing, err = services.Get(ctx, name, metav1.GetOptions{})
	}
	if err != nil {
		return err
	}
	for key, value := range labels {
		if existing.Labels[key] != value {
			return fmt.Errorf("service %s/%s does not match Function label %s", ns, name, key)
		}
	}
	if existing.DeletionTimestamp != nil {
		return fmt.Errorf("service %s/%s is being deleted", ns, name)
	}

	// Update only on drift (selector tracks fn.Generation; instanceID tracks
	// executor restarts) so a steady-state ensure is read-only.
	if equality.Semantic.DeepEqual(existing.Spec.Selector, selector) &&
		existing.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] == gpm.instanceID {
		metrics.RecordFunctionServiceEnsure(ctx, "exists")
		return nil
	}
	updated := existing.DeepCopy()
	updated.Spec.Selector = selector
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	updated.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] = gpm.instanceID
	_, err = services.Update(ctx, updated, metav1.UpdateOptions{})
	if err == nil {
		metrics.RecordFunctionServiceEnsure(ctx, "updated")
	}
	return err
}

// fnSvcEnsureDebounce bounds how often maybeEnsureFunctionService re-runs the
// (read-mostly) ensure per function (per version -- see fnSvcEnsureKey).
const fnSvcEnsureDebounce = 30 * time.Second

// UID isolates Function incarnations. Namespace and version let version
// cleanup invalidate a claim even if no Service was written yet.
type fnSvcKey struct {
	uid                k8sTypes.UID
	namespace, version string
}

// fnSvcEnsureKey builds fn's fnSvcEnsured debounce key -- see fnSvcKey.
func fnSvcEnsureKey(fn *fv1.Function) fnSvcKey {
	return fnSvcKey{uid: fn.UID, namespace: fn.Namespace, version: fn.Labels[fv1.FUNCTION_VERSION]}
}

type fnSvcAttempt struct {
	generation int64
	started    time.Time
}

// claimServiceAttempt deduplicates concurrent requests without making the
// request path wait for a Kubernetes call. Pointer identity also distinguishes
// retries with the same generation and start time.
func (gpm *GenericPoolManager) claimServiceAttempt(key fnSvcKey, generation int64) *fnSvcAttempt {
	for {
		last, exists := gpm.fnSvcEnsured.Load(key)
		if exists {
			prev := last.(*fnSvcAttempt)
			if prev.generation > generation || (prev.generation == generation && time.Since(prev.started) < fnSvcEnsureDebounce) {
				return nil
			}
		}
		attempt := &fnSvcAttempt{generation: generation, started: time.Now()}
		if exists {
			if gpm.fnSvcEnsured.CompareAndSwap(key, last, attempt) {
				return attempt
			}
		} else if _, loaded := gpm.fnSvcEnsured.LoadOrStore(key, attempt); !loaded {
			return attempt
		}
	}
}

// Both cold starts and warm RPC hits repair missing Services. OnceOnly pods
// serve a single request and must never be admitted from EndpointSlices.
func (gpm *GenericPoolManager) maybeEnsureFunctionService(fn *fv1.Function) {
	if !gpm.functionServicesEnabled || fn.Spec.OnceOnly {
		return
	}
	if attempt := gpm.claimServiceAttempt(fnSvcEnsureKey(fn), fn.Generation); attempt != nil {
		// Only metadata is needed by the detached worker.
		snapshot := &fv1.Function{ObjectMeta: *fn.ObjectMeta.DeepCopy()}
		go gpm.ensureFunctionServiceAsync(snapshot, attempt)
	}
}

func (gpm *GenericPoolManager) serviceLock(uid k8sTypes.UID) *sync.Mutex {
	return &gpm.fnSvcLocks[sha256.Sum256([]byte(uid))[0]]
}

// Version cleanup only knows the namespace and version name. A publisher
// takes the Function lock first, then this lock. Each cleanup takes just one.
func (gpm *GenericPoolManager) versionServiceLock(namespace, version string) *sync.Mutex {
	return &gpm.versionSvcLocks[sha256.Sum256([]byte(namespace + "/" + version))[0]]
}

// Check the API directly: a request delayed until after the cleanup sweep
// can still hold an informer snapshot from before the delete. A pinned
// version has its own generation, independent of the live Function.
func functionOwnerCurrent(ctx context.Context, client versioned.Interface, fn *fv1.Function) (bool, error) {
	core := client.CoreV1()
	live, err := core.Functions(fn.Namespace).Get(ctx, fn.Name, metav1.GetOptions{})
	if kerrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if live.UID != fn.UID || live.DeletionTimestamp != nil {
		return false, nil
	}
	version := fn.Labels[fv1.FUNCTION_VERSION]
	if version == "" {
		return live.Generation == fn.Generation, nil
	}
	v, err := core.FunctionVersions(fn.Namespace).Get(ctx, version, metav1.GetOptions{})
	if kerrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return v.DeletionTimestamp == nil && v.Spec.FunctionName == fn.Name &&
		v.Spec.FunctionUID == fn.UID && v.Spec.FunctionGeneration == fn.Generation, nil
}

// Check and publish under the same lock as the cleanup sweep. A worker
// already inside finishes before the sweep. A later worker rechecks its claim.
func (gpm *GenericPoolManager) publishFunctionService(ctx context.Context, fn *fv1.Function, attempt *fnSvcAttempt) error {
	lock := gpm.serviceLock(fn.UID)
	lock.Lock()
	defer lock.Unlock()
	key := fnSvcEnsureKey(fn)
	if key.version != "" {
		versionLock := gpm.versionServiceLock(fn.Namespace, key.version)
		versionLock.Lock()
		defer versionLock.Unlock()
	}
	if current, _ := gpm.fnSvcEnsured.Load(key); current != attempt {
		return nil
	}
	ok, err := functionOwnerCurrent(ctx, gpm.fissionClient, fn)
	if err != nil {
		return err
	}
	if !ok {
		gpm.fnSvcEnsured.CompareAndDelete(key, attempt)
		return nil
	}
	return gpm.ensureFunctionService(ctx, fn)
}

// Retry once outside the lock. An obsolete failure cannot erase a later
// generation's debounce entry or a new attempt after deletion.
func (gpm *GenericPoolManager) ensureFunctionServiceAsync(fn *fv1.Function, attempt *fnSvcAttempt) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := gpm.publishFunctionService(ctx, fn, attempt)
	if err == nil {
		return
	}
	gpm.logger.V(1).Info("retrying function service ensure", "function", fn.Name, "namespace", fn.Namespace, "error", err.Error())
	select {
	case <-time.After(2 * time.Second):
		err = gpm.publishFunctionService(ctx, fn, attempt)
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil && gpm.fnSvcEnsured.CompareAndDelete(fnSvcEnsureKey(fn), attempt) {
		metrics.RecordFunctionServiceEnsure(ctx, "error")
		gpm.logger.Error(err, "failed to ensure function service; warm-path endpoint discovery degrades to executor RPC for this function", "function", fn.Name, "namespace", fn.Namespace)
	}
}

// deleteFunctionService removes every headless Service the executor created
// for this function -- the unversioned one plus every per-version one
// (RFC-0025). Idempotent (no matching Services is success). Driven by the
// Function reconciler on delete — the owner reference covers same-namespace
// installs, this covers cross-namespace ones and keeps both paths symmetric.
//
// Lists by the labels actually stamped in ensureFunctionService
// (FUNCTION_UID + MANAGED_BY_LABEL) rather than deleting the single
// unversioned functionServiceName(fn): a versioned Function has one Service
// per published version, each with its own name, and deleting only the
// unversioned name orphaned every one of them.
func (gpm *GenericPoolManager) deleteFunctionService(ctx context.Context, fn *fv1.Function) error {
	lock := gpm.serviceLock(fn.UID)
	lock.Lock()
	defer lock.Unlock()
	return gpm.deleteHeadlessServices(ctx, fn.Namespace, labels.Set{fv1.FUNCTION_UID: string(fn.UID)})
}

// CleanupFunctionVersion removes only the headless Service of the retired
// version. Specialized pods still drain through the normal idle reaper.
func (gpm *GenericPoolManager) CleanupFunctionVersion(ctx context.Context, namespace, version string) error {
	lock := gpm.versionServiceLock(namespace, version)
	lock.Lock()
	defer lock.Unlock()

	// A new publication can reuse the name while cleanup waits for a writer.
	_, err := gpm.fissionClient.CoreV1().FunctionVersions(namespace).Get(ctx, version, metav1.GetOptions{})
	if !kerrors.IsNotFound(err) {
		return err
	}
	gpm.fnSvcEnsured.Range(func(k, v any) bool {
		key := k.(fnSvcKey)
		if key.namespace == namespace && key.version == version {
			gpm.fnSvcEnsured.CompareAndDelete(k, v)
		}
		return true
	})
	return gpm.deleteHeadlessServices(ctx, namespace, labels.Set{
		fv1.FUNCTION_NAMESPACE: namespace,
		fv1.FUNCTION_VERSION:   version,
	})
}

func (gpm *GenericPoolManager) deleteHeadlessServices(ctx context.Context, namespace string, match labels.Set) error {
	ns := gpm.nsResolver.GetFunctionNS(namespace)
	match[fv1.MANAGED_BY_LABEL] = fv1.MANAGED_BY_VALUE
	match[fv1.EXECUTOR_TYPE] = string(fv1.ExecutorTypePoolmgr)
	selector := match.AsSelector().String()
	svcs, err := gpm.kubernetesClient.CoreV1().Services(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return err
	}
	// Fail-fast on the first delete error rather than aggregating: the
	// reconciler retries the whole delete on any error, which
	// re-Lists and re-attempts every remaining Service (including ones this
	// pass already deleted, now idempotently absent) -- no partial-progress
	// state to preserve across attempts, so there's nothing an aggregated
	// error would buy over the simpler early return.
	for i := range svcs.Items {
		if err := gpm.deleteObservedService(ctx, &svcs.Items[i]); err != nil {
			return err
		}
	}
	return nil
}

// deleteObservedService protects both a recreated Service and a selector
// change on the same Service. On conflict the reconciler rechecks ownership.
func (gpm *GenericPoolManager) deleteObservedService(ctx context.Context, svc *apiv1.Service) error {
	err := gpm.kubernetesClient.CoreV1().Services(svc.Namespace).Delete(ctx, svc.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &svc.UID, ResourceVersion: &svc.ResourceVersion},
	})
	if kerrors.IsNotFound(err) {
		return nil
	}
	return err
}

func functionServiceLabels() labels.Set {
	return labels.Set{
		fv1.MANAGED_BY_LABEL: fv1.MANAGED_BY_VALUE,
		fv1.EXECUTOR_TYPE:    string(fv1.ExecutorTypePoolmgr),
	}
}

// List Services before owners so a publication after the owner snapshot
// cannot appear orphaned. Group by source namespace to bound API reads even
// when many Functions share a workload namespace.
func (gpm *GenericPoolManager) adoptFunctionServices(ctx context.Context, wg *sync.WaitGroup) {
	gpm.serviceAdoptionAttempted = true
	opts := metav1.ListOptions{LabelSelector: functionServiceLabels().AsSelector().String()}
	for _, ns := range gpm.nsResolver.FunctionNamespaces() {
		list, err := gpm.kubernetesClient.CoreV1().Services(ns).List(ctx, opts)
		if err != nil {
			gpm.logger.Error(err, "error listing function services for adoption", "namespace", ns)
			continue
		}
		groups := make(map[string][]*apiv1.Service)
		for i := range list.Items {
			svc := &list.Items[i]
			source := svc.Labels[fv1.FUNCTION_NAMESPACE]
			if svc.DeletionTimestamp != nil || svc.Spec.ClusterIP != apiv1.ClusterIPNone ||
				!gpm.nsResolver.IsTenant(source) || gpm.nsResolver.GetFunctionNS(source) != ns {
				continue
			}
			groups[source] = append(groups[source], svc)
		}
		for source, services := range groups {
			gpm.adoptTenantServices(ctx, wg, source, services)
		}
	}
}

func (gpm *GenericPoolManager) adoptTenantServices(ctx context.Context, wg *sync.WaitGroup, source string, services []*apiv1.Service) {
	core := gpm.fissionClient.CoreV1()
	functions, err := core.Functions(source).List(ctx, metav1.ListOptions{})
	if err != nil {
		gpm.logger.Error(err, "cannot verify function service owners", "namespace", source)
		return
	}
	owners := make(map[string]string, len(functions.Items))
	for i := range functions.Items {
		fn := &functions.Items[i]
		if fn.DeletionTimestamp == nil {
			owners[fn.Name] = string(fn.UID)
		}
	}
	versions := make(map[string]*fv1.FunctionVersion)
	for _, svc := range services {
		if svc.Labels[fv1.FUNCTION_VERSION] == "" {
			continue
		}
		list, err := core.FunctionVersions(source).List(ctx, metav1.ListOptions{})
		if err != nil {
			gpm.logger.Error(err, "cannot verify version service owners", "namespace", source)
			return
		}
		for i := range list.Items {
			v := &list.Items[i]
			versions[v.Name] = v
		}
		break
	}
	for _, svc := range services {
		name, uid := svc.Labels[fv1.FUNCTION_NAME], svc.Labels[fv1.FUNCTION_UID]
		if name == "" || uid == "" {
			continue
		}
		live := owners[name] == uid
		if version := svc.Labels[fv1.FUNCTION_VERSION]; version != "" {
			v := versions[version]
			live = live && v != nil && v.DeletionTimestamp == nil &&
				v.Spec.FunctionName == name && string(v.Spec.FunctionUID) == uid &&
				strconv.FormatInt(v.Spec.FunctionGeneration, 10) == svc.Spec.Selector[fv1.FUNCTION_GENERATION]
		}
		wg.Go(func() {
			// Both mutations use the listed UID and resourceVersion.
			var err error
			if !live {
				err = gpm.deleteObservedService(ctx, svc)
			} else if svc.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] != gpm.instanceID {
				if svc.Annotations == nil {
					svc.Annotations = make(map[string]string)
				}
				svc.Annotations[fv1.EXECUTOR_INSTANCEID_LABEL] = gpm.instanceID
				_, err = gpm.kubernetesClient.CoreV1().Services(svc.Namespace).Update(ctx, svc, metav1.UpdateOptions{})
			}
			if err != nil {
				gpm.logger.Error(err, "failed to reconcile function service at startup", "service", svc.Name, "namespace", svc.Namespace)
			}
		})
	}
}
