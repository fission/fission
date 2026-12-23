// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package statesvc

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	ctrlreconcile "sigs.k8s.io/controller-runtime/pkg/reconcile"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/statestore"
)

// stateFinalizer gates a stateful Function's deletion on its keyspace's
// lifecycle decision: purge (the default) or retain. Without it, deleting the
// Function would silently orphan the keyspace — an unbounded namespace-budget
// leak (RFC-0023 open question, resolved to purge-by-default).
const stateFinalizer = "fission.io/state-cleanup"

// AnnotationStateRetain, when "true" on a Function, keeps its keyspace's data
// on delete (explicit operator retention; re-creating a Function with the
// same keyspace re-attaches to the retained data).
const AnnotationStateRetain = "fission.io/state-retain"

// deletionTimestampPredicate passes Update events where the object is being
// deleted; GenerationChangedPredicate drops them (DeletionTimestamp does not
// bump Generation), which would wedge finalizer-held Functions. Same idiom as
// the executor's funcreconciler.
var deletionTimestampPredicate = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		return e.ObjectNew != nil && !e.ObjectNew.GetDeletionTimestamp().IsZero()
	},
}

// functionStateReconciler keeps the FunctionIndex in sync with Function CRDs
// and owns the state-cleanup finalizer. It runs on every statesvc replica (no
// leader election — each replica needs its own index, like mcp); the
// finalizer work is idempotent (purging an empty keyspace is a no-op and
// finalizer updates retry on conflict), so concurrent replicas are safe.
type functionStateReconciler struct {
	logger    logr.Logger
	client    client.Client
	apiReader client.Reader // uncached ownership and finalizer checks
	index     *FunctionIndex
	kv        statestore.KVStore // scoped store; purge respects no quota (deletes only)
}

// withInitialIndex serializes the initial snapshot with normal reconciles.
// A failed cache read leaves readiness false and the queue retries the key.
func (r *functionStateReconciler) withInitialIndex(cache client.Reader, isTenant func(string) bool, ready *atomic.Bool) ctrlreconcile.Func {
	var mu sync.Mutex
	initialize := func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if ready.Load() {
			return nil
		}
		if err := r.index.seed(ctx, cache, isTenant); err != nil {
			return err
		}
		ready.Store(true)
		return nil
	}
	return func(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
		if !ready.Load() {
			if err := initialize(ctx); err != nil {
				return ctrl.Result{}, err
			}
		}
		if req == (ctrl.Request{}) {
			return ctrl.Result{}, nil
		}
		return r.Reconcile(ctx, req)
	}
}

func (r *functionStateReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	fn := &fv1.Function{}
	if err := r.apiReader.Get(ctx, req.NamespacedName, fn); err != nil {
		if apierrors.IsNotFound(err) {
			r.index.Delete(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !fn.DeletionTimestamp.IsZero() {
		return r.reconcileDeletion(ctx, fn)
	}

	if fn.Spec.State == nil {
		// Opted out (or never opted in): drop from the index and release any
		// finalizer so the opt-out never wedges a later delete. Deliberately
		// NO purge here: opt-out is reversible (re-adding the same keyspace
		// re-attaches to the data), unlike delete; the operator reclaims a
		// truly abandoned keyspace via `fission fn state delete` (admin path
		// reaches unclaimed keyspaces) or by deleting the function while
		// still opted in.
		r.index.Delete(req.NamespacedName)
		if controllerutil.ContainsFinalizer(fn, stateFinalizer) {
			if _, err := r.updateFinalizerWithRetry(ctx, fn, func(f *fv1.Function) bool {
				return controllerutil.RemoveFinalizer(f, stateFinalizer)
			}); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{}, nil
	}

	r.index.Upsert(req.NamespacedName, fn.Spec.State)
	if !controllerutil.ContainsFinalizer(fn, stateFinalizer) {
		if _, err := r.updateFinalizerWithRetry(ctx, fn, func(f *fv1.Function) bool {
			return controllerutil.AddFinalizer(f, stateFinalizer)
		}); err != nil {
			return ctrl.Result{}, err
		}
	}
	return ctrl.Result{}, nil
}

// reconcileDeletion purges the keyspace (unless retained or still claimed by
// another Function) and releases the finalizer. Purge failure keeps the
// finalizer so the delete retries rather than silently orphaning data.
func (r *functionStateReconciler) reconcileDeletion(ctx context.Context, fn *fv1.Function) (ctrl.Result, error) {
	nn := types.NamespacedName{Namespace: fn.Namespace, Name: fn.Name}
	// Stop authorizing new requests through this replica.
	r.index.Delete(nn)
	if !controllerutil.ContainsFinalizer(fn, stateFinalizer) {
		return ctrl.Result{}, nil
	}
	if fn.Spec.State != nil && fn.Annotations[AnnotationStateRetain] != "true" {
		if err := r.purgeKeyspace(ctx, fn); err != nil {
			return ctrl.Result{}, err
		}
	}

	if _, err := r.updateFinalizerWithRetry(ctx, fn, func(f *fv1.Function) bool {
		return controllerutil.RemoveFinalizer(f, stateFinalizer)
	}); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// The local index can be incomplete during startup or a relist. Use one
// API snapshot for both the deleting owner and every possible claimant.
func (r *functionStateReconciler) canPurge(ctx context.Context, observed *fv1.Function, keyspace string) (bool, error) {
	var list fv1.FunctionList
	if err := r.apiReader.List(ctx, &list, client.InNamespace(observed.Namespace)); err != nil {
		return false, err
	}
	owner := false
	for i := range list.Items {
		fn := &list.Items[i]
		if fn.Spec.State == nil || fn.Spec.State.EffectiveKeyspace(fn.Name) != keyspace {
			continue
		}
		if fn.Name == observed.Name {
			owner = fn.UID == observed.UID && fn.Generation == observed.Generation &&
				!fn.DeletionTimestamp.IsZero() && controllerutil.ContainsFinalizer(fn, stateFinalizer) &&
				fn.Annotations[AnnotationStateRetain] != "true"
		} else if fn.DeletionTimestamp.IsZero() || fn.Annotations[AnnotationStateRetain] == "true" {
			return false, nil
		}
	}
	return owner, nil
}

func (r *functionStateReconciler) purgeKeyspace(ctx context.Context, fn *fv1.Function) error {
	scope := statestore.Scope{Namespace: fn.Namespace, Owner: StateOwner, Keyspace: fn.Spec.State.EffectiveKeyspace(fn.Name)}
	purge, ok := r.kv.(statestore.PurgeKV)
	if !ok {
		return statestore.ErrCapabilityUnavailable
	}
	for {
		mark, err := purge.MarkForPurge(ctx, scope)
		if err != nil {
			return err
		}
		if mark == "" {
			return nil
		}
		// Mark before taking the ownership snapshot. A new claimant is
		// either visible in the snapshot or its writes clear the mark.
		// Never retry a deletion with a mark from a previous page.
		ok, err := r.canPurge(ctx, fn, scope.Keyspace)
		if err != nil {
			return err
		}
		if !ok {
			r.logger.Info("skipping state purge after ownership check", "function", fn.Name, "namespace", fn.Namespace, "keyspace", scope.Keyspace)
			return nil
		}
		if err := purge.DeleteMarked(ctx, scope, mark); err != nil {
			return err
		}
	}
}

// updateFinalizerWithRetry re-reads and re-applies mutate under
// RetryOnConflict (the funcreconciler idiom): benign write races retry
// against fresh state, and a vanished Function counts as done.
func (r *functionStateReconciler) updateFinalizerWithRetry(ctx context.Context, observed *fv1.Function, mutate func(*fv1.Function) bool) (gone bool, err error) {
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fn := &fv1.Function{}
		if err := r.apiReader.Get(ctx, client.ObjectKeyFromObject(observed), fn); err != nil {
			return err
		}
		if fn.UID != observed.UID || fn.Generation != observed.Generation ||
			fn.DeletionTimestamp.IsZero() != observed.DeletionTimestamp.IsZero() {
			return nil // the newer observation owns this decision
		}
		if !mutate(fn) {
			return nil
		}
		return r.client.Update(ctx, fn)
	})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	return false, err
}
