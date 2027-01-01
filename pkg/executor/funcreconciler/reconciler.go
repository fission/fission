// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

// Package funcreconciler holds the executor's single Function reconciler. It
// replaces the per-executor-type Function reconcilers (poolmgr, newdeploy,
// container) with one reconciler that resolves each Function's executor type and
// dispatches the create/update/delete to the owning type via
// executortype.FuncReconciler. Sharing one reconciler means one Function
// workqueue, one predicate evaluation per event, and one last-reconciled cache
// instead of one set per executor type — and it makes executor-type transitions
// atomic: the same reconcile tears the old type down and builds the new, where
// previously two independent reconcilers had to converge.
package funcreconciler

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/controller"
	"github.com/fission/fission/pkg/executor/executortype"
	"github.com/fission/fission/pkg/utils"
)

// deleteOnlyPredicate passes only Delete events. The drift watch uses it so a
// Function is re-enqueued when one of its backing objects is removed out-of-band,
// but NOT on Create (the executor creates them itself) or Update — crucially, the
// newdeploy idle reaper *scales* the Deployment toward MinScale (it never deletes
// it), so reacting to Updates would fight the reaper and churn the workqueue.
var deleteOnlyPredicate = predicate.Funcs{
	CreateFunc:  func(event.CreateEvent) bool { return false },
	UpdateFunc:  func(event.UpdateEvent) bool { return false },
	DeleteFunc:  func(event.DeleteEvent) bool { return true },
	GenericFunc: func(event.GenericEvent) bool { return false },
}

// ownedObjectToFunction maps a managed Deployment/Service back to the Function
// that owns it, via the function-identifying labels getDeployLabels stamps. The
// labels carry the Function CR's own name/namespace (not the workload namespace),
// so the request points straight at the Function. Returns nil for an object
// without them (it is not ours).
func ownedObjectToFunction(_ context.Context, obj client.Object) []reconcile.Request {
	l := obj.GetLabels()
	name, ns := l[fv1.FUNCTION_NAME], l[fv1.FUNCTION_NAMESPACE]
	if name == "" || ns == "" {
		return nil
	}
	// With a cluster-wide cache (dynamic OR cluster mode) the drift watch sees
	// workloads cluster-wide; a leftover managed object in a namespace not in the
	// tenant set must not re-enqueue its Function (the membership predicate gates
	// .For but not this mapper). Drop it so a non-tenant namespace stops
	// reconciling immediately.
	if utils.CrdWatchClusterWide() && !utils.DefaultNSResolver().IsTenant(ns) {
		return nil
	}
	return []reconcile.Request{{Name: name, Namespace: ns}}
}

// functionFinalizer gates a Function's deletion on the executor tearing its
// backing workloads down. It is the reliable mechanism for cross-namespace
// cleanup: owner-reference GC cannot reach a Deployment/Service/HPA in a
// different namespace than the Function CR (see GetFunctionNS), so the executor
// must observe the delete and tear them down before the object is collected.
// Toggled by the chart-wide finalizerEnabled value (default on); when off, the
// finalizer is drained from any object that carries it so deletes never wedge.
const functionFinalizer = "fission.io/function-cleanup"

// deletionTimestampPredicate passes Update events where the object is being
// deleted (DeletionTimestamp set). The shared GenerationOrUIDChanged drops
// these — setting DeletionTimestamp leaves Generation unchanged — which would
// leave a finalizer-held Function unreconciled and wedge its delete. OR'd with
// GenerationOrUIDChanged so spec changes still trigger and status-only writes
// are still filtered.
var deletionTimestampPredicate = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectNew != nil && !e.ObjectNew.GetDeletionTimestamp().IsZero()
	},
}

// funcReconcileConcurrency is the shared Function reconciler's worker count. A
// reconcile can block for up to the specialization timeout: createFunction
// (first sight, or recreating a drifted-away workload) waits in waitForDeploy for
// the Deployment to become available. With a single worker that wait would
// head-of-line-block every other function's reconcile — and merging the three
// per-type reconcilers (each previously its own 1-worker controller, so a
// blocking newdeploy create never stalled container/poolmgr) into one collapsed
// that cross-type isolation. Several workers restore it; controller-runtime still
// serializes reconciles per Function key, so per-function state stays safe.
// Sized above the integration suite's parallelism (-parallel 6) so several
// concurrent first-sight/drift creates can be in their waitForDeploy wait
// without starving unrelated functions' updates.
const funcReconcileConcurrency = 10

// functionReconciler dispatches Function events to the executor type that owns
// each Function. It owns the last-reconciled Function per key, which supplies the
// "old" object backends diff against on update, the previous executor type on a
// transition, and the object to tear down on delete.
type functionReconciler struct {
	logger         logr.Logger
	client         client.Client
	apiReader      client.Reader
	backends       map[fv1.ExecutorType]executortype.FuncReconciler
	finalizer      bool                     // add+honour the cleanup finalizer (opt-in)
	tenants        *utils.NamespaceResolver // nil for a namespace-scoped cache
	lastReconciled sync.Map                 // client.ObjectKey -> *fv1.Function
}

// updateFinalizerWithRetry reads directly from the API on every conflict.
// A new UID, spec or deletion event belongs to a separate reconcile. Return
// stale in that case so the caller also skips dispatch of the obsolete spec.
func (r *functionReconciler) updateFinalizerWithRetry(ctx context.Context, observed *fv1.Function, mutate func(*fv1.Function) bool) (stale bool, err error) {
	key := client.ObjectKeyFromObject(observed)
	// The first patch uses the resource version already in the cache.
	candidate := observed
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fn := candidate
		candidate = nil
		if fn == nil || fn.ResourceVersion == "" {
			fn = &fv1.Function{}
			if err := r.apiReader.Get(ctx, key, fn); err != nil {
				return err
			}
		}
		if fn.UID != observed.UID || fn.Generation != observed.Generation ||
			fn.DeletionTimestamp.IsZero() != observed.DeletionTimestamp.IsZero() {
			stale = true
			return nil
		}
		// Only metadata belongs in this diff. A full typed update can drop
		// spec fields added by a newer CRD during a rolling upgrade.
		base := &fv1.Function{ObjectMeta: fn.ObjectMeta}
		target := base.DeepCopy()
		if !mutate(target) {
			return nil
		}
		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		return r.client.Patch(ctx, target, patch)
	})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	return stale, err
}

// retirePrevious keeps the cleanup target until the backend succeeds.
// A failed create after a successful teardown must not replay that teardown.
func (r *functionReconciler) retirePrevious(ctx context.Context, old *fv1.Function) error {
	if b, ok := r.backends[old.GetExecutorType()]; ok {
		if err := b.DeleteFunction(ctx, old); err != nil {
			return err
		}
	}
	r.lastReconciled.Delete(client.ObjectKeyFromObject(old))
	return nil
}

// A terminating Function may first appear on an informer relist after
// offboarding. Admit only the deletion that still needs our finalizer.
func functionWatch(tenants *utils.NamespaceResolver) predicate.Predicate {
	changes := predicate.Or(controller.GenerationOrUIDChanged(), deletionTimestampPredicate)
	if tenants == nil {
		return changes
	}
	return predicate.And(changes, predicate.NewPredicateFuncs(func(obj client.Object) bool {
		return obj != nil && (tenants.IsTenant(obj.GetNamespace()) ||
			(!obj.GetDeletionTimestamp().IsZero() && controllerutil.ContainsFinalizer(obj, functionFinalizer)))
	}))
}

// Offboarding revokes workload RBAC. Never dispatch a backend for an
// unowned namespace. Confirm membership directly before dropping our
// finalizer because the resolver can lag startup or re-onboarding.
func (r *functionReconciler) drainOffboarded(ctx context.Context, fn *fv1.Function) (ctrl.Result, error) {
	if fn.DeletionTimestamp.IsZero() || !controllerutil.ContainsFinalizer(fn, functionFinalizer) {
		return ctrl.Result{}, nil
	}
	var tenants fv1.FissionTenantList
	if err := r.apiReader.List(ctx, &tenants); err != nil {
		return ctrl.Result{}, err
	}
	for i := range tenants.Items {
		ft := &tenants.Items[i]
		if ft.Spec.Namespace == fn.Namespace && ft.DeletionTimestamp.IsZero() {
			return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
		}
	}
	var readmitted bool
	stale, err := r.updateFinalizerWithRetry(ctx, fn, func(live *fv1.Function) bool {
		readmitted = r.tenants.IsTenant(live.Namespace)
		return !readmitted && controllerutil.RemoveFinalizer(live, functionFinalizer)
	})
	if readmitted {
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	if err == nil && !stale {
		r.lastReconciled.Delete(client.ObjectKeyFromObject(fn))
	}
	return ctrl.Result{}, err
}

func (r *functionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var old *fv1.Function
	if v, ok := r.lastReconciled.Load(req.NamespacedName); ok {
		old = v.(*fv1.Function)
	}
	fn := &fv1.Function{}
	if err := r.client.Get(ctx, req.NamespacedName, fn); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		if r.tenants != nil && !r.tenants.IsTenant(req.Namespace) {
			r.lastReconciled.Delete(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		if old == nil {
			return ctrl.Result{}, nil
		}
		// A cache miss alone cannot authorize teardown. Preserve the last
		// successful spec for the next diff while the informer catches up.
		err = r.apiReader.Get(ctx, req.NamespacedName, &fv1.Function{})
		if err == nil {
			return ctrl.Result{RequeueAfter: 30 * time.Second}, nil
		}
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.retirePrevious(ctx, old)
	}

	// A queued key can outlive membership or resolve to a replacement.
	if r.tenants != nil && !r.tenants.IsTenant(fn.Namespace) {
		return r.drainOffboarded(ctx, fn)
	}
	deleting := !fn.DeletionTimestamp.IsZero()
	held := controllerutil.ContainsFinalizer(fn, functionFinalizer)
	if deleting && !held {
		// Another finalizer holds the object. Keep the cleanup target for NotFound.
		return ctrl.Result{}, nil
	}
	if !deleting && held != r.finalizer {
		stale, err := r.updateFinalizerWithRetry(ctx, fn, func(f *fv1.Function) bool {
			if r.finalizer {
				return controllerutil.AddFinalizer(f, functionFinalizer)
			}
			return controllerutil.RemoveFinalizer(f, functionFinalizer)
		})
		if err != nil || stale {
			return ctrl.Result{}, err
		}
	}

	// The queue can combine an executor switch or name reuse with deletion.
	// Retire the previous owner before releasing the current finalizer.
	newType := fn.GetExecutorType()
	if old != nil && (old.UID != fn.UID || old.GetExecutorType() != newType) {
		if err := r.retirePrevious(ctx, old); err != nil {
			return ctrl.Result{}, err
		}
		old = nil
	}

	if deleting {
		if b, ok := r.backends[newType]; ok {
			if err := b.DeleteFunction(ctx, fn); err != nil {
				return ctrl.Result{}, err
			}
		}
		if _, err := r.updateFinalizerWithRetry(ctx, fn, func(f *fv1.Function) bool {
			return controllerutil.RemoveFinalizer(f, functionFinalizer)
		}); err != nil {
			return ctrl.Result{}, err
		}
		r.lastReconciled.Delete(req.NamespacedName)
		return ctrl.Result{}, nil
	}

	backend, ok := r.backends[newType]
	if !ok {
		// No executor type manages this type (shouldn't happen — CEL validation
		// restricts ExecutorType to the known set). Any old incarnation was already
		// torn down above; drop the cache entry so we don't retain a stale object.
		r.lastReconciled.Delete(req.NamespacedName)
		return ctrl.Result{}, nil
	}

	if err := backend.ReconcileFunction(ctx, old, fn); err != nil {
		return ctrl.Result{}, err
	}
	r.lastReconciled.Store(req.NamespacedName, fn.DeepCopy())
	return ctrl.Result{}, nil
}

// collectBackends returns the executor types that reconcile Functions, keyed by
// executor type. (Every current type does; the filter future-proofs against a
// type that opts out.)
func collectBackends(executorTypes map[fv1.ExecutorType]executortype.ExecutorType) map[fv1.ExecutorType]executortype.FuncReconciler {
	backends := make(map[fv1.ExecutorType]executortype.FuncReconciler, len(executorTypes))
	for name, et := range executorTypes {
		if b, ok := et.(executortype.FuncReconciler); ok {
			backends[name] = b
		}
	}
	return backends
}

// RegisterReconciler wires the single Function reconciler onto the executor
// Manager, dispatching to the executor types that implement FuncReconciler. If no
// executor type reconciles Functions, no reconciler is registered and nil is
// returned. finalizerEnabled opts the reconciler into the cleanup finalizer
// (reliable cross-namespace teardown); when false, any existing cleanup finalizer
// is drained instead.
//
// Watch spec changes, replacements and deletion requests. A deletion request
// leaves the generation unchanged but must reach the reconciler to release
// the finalizer. Ignore status-only updates to live Functions.
func RegisterReconciler(mgr ctrl.Manager, logger logr.Logger, executorTypes map[fv1.ExecutorType]executortype.ExecutorType, finalizerEnabled bool) error {
	backends := collectBackends(executorTypes)
	if len(backends) == 0 {
		return nil
	}

	names := make([]string, 0, len(backends))
	for name := range backends {
		names = append(names, string(name))
	}
	sort.Strings(names)
	logger.V(1).Info("registering shared function reconciler", "executor_types", names, "finalizer", finalizerEnabled)

	r := &functionReconciler{
		logger:    logger.WithName("function_reconciler"),
		client:    mgr.GetClient(),
		apiReader: mgr.GetAPIReader(),
		backends:  backends,
		finalizer: finalizerEnabled,
	}

	// Built directly (not via controller.Register) because this reconciler needs
	// .Watches() in addition to .For(): besides Function spec/delete events, it
	// watches the Deployments and Services it manages so a backing object deleted
	// out-of-band re-enqueues the owning Function, which recreates it (drift
	// self-healing). The Manager cache already scopes those types to
	// executor-managed objects (executorManagedSelector), so only newdeploy /
	// container workloads reach the delete-only watch.
	if utils.CrdWatchClusterWide() {
		r.tenants = utils.DefaultNSResolver()
	}
	b := builder.ControllerManagedBy(mgr).
		Named(controller.Name(mgr, "executor-function")).
		WithOptions(ctrlcontroller.Options{MaxConcurrentReconciles: funcReconcileConcurrency}).
		For(&fv1.Function{}, builder.WithPredicates(functionWatch(r.tenants))).
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(ownedObjectToFunction),
			builder.WithPredicates(deleteOnlyPredicate)).
		Watches(&corev1.Service{}, handler.EnqueueRequestsFromMapFunc(ownedObjectToFunction),
			builder.WithPredicates(deleteOnlyPredicate))
	return controller.CompleteTenantScoped(mgr, b, &fv1.Function{}, r)
}
