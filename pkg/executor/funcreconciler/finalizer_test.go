// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package funcreconciler

import (
	"context"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/executor/executortype"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
)

func newReconcilerWith(c client.Client, finalizer bool, nd *fakeBackend) *functionReconciler {
	return &functionReconciler{
		logger:    logr.Discard(),
		client:    c,
		apiReader: c,
		finalizer: finalizer,
		backends:  map[fv1.ExecutorType]executortype.FuncReconciler{fv1.ExecutorTypeNewdeploy: nd},
	}
}

func TestFunctionReconcilerFinalizer(t *testing.T) {
	key := types.NamespacedName{Name: "fn", Namespace: "default"}
	req := ctrl.Request{NamespacedName: key}

	t.Run("enabled: a live function gets the finalizer added and is still reconciled", func(t *testing.T) {
		nd := &fakeBackend{}
		c := crClient(fn("fn", fv1.ExecutorTypeNewdeploy, "u1"))
		r := newReconcilerWith(c, true, nd)

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		got := &fv1.Function{}
		require.NoError(t, c.Get(t.Context(), key, got))
		assert.True(t, controllerutil.ContainsFinalizer(got, functionFinalizer), "finalizer must be added")
		assert.Len(t, nd.reconciled, 1, "reconcile must still run after adding the finalizer")
	})

	t.Run("disabled: an existing finalizer is drained and the function is still reconciled", func(t *testing.T) {
		nd := &fakeBackend{}
		f := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
		f.Finalizers = []string{functionFinalizer}
		c := crClient(f)
		r := newReconcilerWith(c, false, nd)

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		got := &fv1.Function{}
		require.NoError(t, c.Get(t.Context(), key, got))
		assert.False(t, controllerutil.ContainsFinalizer(got, functionFinalizer), "finalizer must be drained when disabled")
		assert.Len(t, nd.reconciled, 1)
	})

	t.Run("deletion with our finalizer tears the workloads down then releases the finalizer", func(t *testing.T) {
		nd := &fakeBackend{}
		f := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
		f.Finalizers = []string{functionFinalizer}
		c := crClient(f)
		// Delete sets DeletionTimestamp (the finalizer keeps the object around).
		require.NoError(t, c.Delete(t.Context(), f))
		r := newReconcilerWith(c, true, nd)
		r.lastReconciled.Store(key, fn("fn", fv1.ExecutorTypeNewdeploy, "u1"))

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		assert.Equal(t, []string{"fn"}, nd.deleted, "workloads must be torn down on delete")
		got := &fv1.Function{}
		err = c.Get(t.Context(), key, got)
		assert.True(t, apierrors.IsNotFound(err), "removing the last finalizer lets the object be collected")
		_, cached := r.lastReconciled.Load(key)
		assert.False(t, cached, "cache entry dropped after teardown")
	})

	t.Run("deletion teardown error keeps the finalizer for a retry", func(t *testing.T) {
		nd := &fakeBackend{deleteErr: assert.AnError}
		f := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
		f.Finalizers = []string{functionFinalizer}
		c := crClient(f)
		require.NoError(t, c.Delete(t.Context(), f))
		r := newReconcilerWith(c, true, nd)

		_, err := r.Reconcile(t.Context(), req)
		require.Error(t, err)

		got := &fv1.Function{}
		require.NoError(t, c.Get(t.Context(), key, got))
		assert.True(t, controllerutil.ContainsFinalizer(got, functionFinalizer), "finalizer kept so teardown is retried")
	})

	t.Run("deletion without our finalizer is a no-op and leaves the cache for the NotFound path", func(t *testing.T) {
		nd := &fakeBackend{}
		f := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
		f.Finalizers = []string{"someone-else/keep"}
		c := crClient(f)
		require.NoError(t, c.Delete(t.Context(), f))
		r := newReconcilerWith(c, true, nd)
		r.lastReconciled.Store(key, fn("fn", fv1.ExecutorTypeNewdeploy, "u1"))

		_, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)

		assert.Empty(t, nd.deleted, "not our finalizer: teardown deferred to the NotFound path")
		_, cached := r.lastReconciled.Load(key)
		assert.True(t, cached, "cache retained for the NotFound path to tear down later")
	})
}

// clientWithUpdateErr builds a fake client seeded with objs whose Update calls
// all fail with updateErr — exercising the finalizer Update race tolerance
// (persistent failure: every attempt fails).
func clientWithUpdateErr(updateErr error, objs ...client.Object) client.Client {
	return fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
				return updateErr
			},
		}).
		Build()
}

// clientWithTransientUpdateErr builds a fake client whose first failN Update
// calls fail with updateErr and then succeed — exercising RetryOnConflict's
// re-read-and-retry loop converging on a real write.
func clientWithTransientUpdateErr(updateErr error, failN int, objs ...client.Object) client.Client {
	calls := 0
	return fake.NewClientBuilder().
		WithScheme(scheme.Scheme).
		WithObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				calls++
				if calls <= failN {
					return updateErr
				}
				return c.Update(ctx, obj, opts...)
			},
		}).
		Build()
}

func TestFunctionReconcilerFinalizerUpdateRace(t *testing.T) {
	key := types.NamespacedName{Name: "fn", Namespace: "default"}
	req := ctrl.Request{NamespacedName: key}
	gr := fv1.SchemeGroupVersion.WithResource("functions").GroupResource()

	deletingFn := func() *fv1.Function {
		f := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
		// The fake client rejects a DeletionTimestamp object without a finalizer,
		// so seed one and Delete() it to set the timestamp.
		f.Finalizers = []string{functionFinalizer}
		return f
	}

	t.Run("delete path: finalizer-remove Update returns NotFound -> tolerated, no requeue", func(t *testing.T) {
		nd := &fakeBackend{}
		c := clientWithUpdateErr(apierrors.NewNotFound(gr, "fn"), deletingFn())
		require.NoError(t, c.Delete(t.Context(), deletingFn()))
		r := newReconcilerWith(c, true, nd)
		r.lastReconciled.Store(key, fn("fn", fv1.ExecutorTypeNewdeploy, "u1"))

		res, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
		assert.Equal(t, []string{"fn"}, nd.deleted, "teardown must have run before the Update")
		_, cached := r.lastReconciled.Load(key)
		assert.False(t, cached, "cache entry dropped on the NotFound branch")
	})

	t.Run("delete path: finalizer-remove Update Conflicts twice then succeeds -> absorbed, finalizer released", func(t *testing.T) {
		nd := &fakeBackend{}
		c := clientWithTransientUpdateErr(apierrors.NewConflict(gr, "fn", assert.AnError), 2, deletingFn())
		require.NoError(t, c.Delete(t.Context(), deletingFn()))
		r := newReconcilerWith(c, true, nd)
		r.lastReconciled.Store(key, fn("fn", fv1.ExecutorTypeNewdeploy, "u1"))

		res, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res, "conflicts absorbed by RetryOnConflict; no deprecated Requeue")
		assert.Equal(t, []string{"fn"}, nd.deleted, "teardown ran before the finalizer release")

		got := &fv1.Function{}
		err = c.Get(t.Context(), key, got)
		assert.True(t, apierrors.IsNotFound(err), "removing the last finalizer let the object be collected")
		_, cached := r.lastReconciled.Load(key)
		assert.False(t, cached, "cache entry dropped after teardown")
	})

	t.Run("delete path: finalizer-remove Update persistently Conflicts -> retry exhausts, error surfaced", func(t *testing.T) {
		nd := &fakeBackend{}
		c := clientWithUpdateErr(apierrors.NewConflict(gr, "fn", assert.AnError), deletingFn())
		require.NoError(t, c.Delete(t.Context(), deletingFn()))
		r := newReconcilerWith(c, true, nd)

		_, err := r.Reconcile(t.Context(), req)
		require.Error(t, err)
		assert.True(t, apierrors.IsConflict(err), "bounded retry exhausts and surfaces the Conflict")
	})

	t.Run("add path: finalizer-add Update returns NotFound -> tolerated, no requeue", func(t *testing.T) {
		nd := &fakeBackend{}
		c := clientWithUpdateErr(apierrors.NewNotFound(gr, "fn"), fn("fn", fv1.ExecutorTypeNewdeploy, "u1"))
		r := newReconcilerWith(c, true, nd)

		res, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res)
	})

	t.Run("add path: finalizer-add Update Conflicts twice then succeeds -> absorbed, finalizer added", func(t *testing.T) {
		nd := &fakeBackend{}
		c := clientWithTransientUpdateErr(apierrors.NewConflict(gr, "fn", assert.AnError), 2, fn("fn", fv1.ExecutorTypeNewdeploy, "u1"))
		r := newReconcilerWith(c, true, nd)

		res, err := r.Reconcile(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, ctrl.Result{}, res, "conflicts absorbed by RetryOnConflict; no deprecated Requeue")

		got := &fv1.Function{}
		require.NoError(t, c.Get(t.Context(), key, got))
		assert.True(t, controllerutil.ContainsFinalizer(got, functionFinalizer), "finalizer added after the retry converged")
		assert.Len(t, nd.reconciled, 1, "reconcile still runs after the finalizer add")
	})

	t.Run("add path: finalizer-add Update persistently Conflicts -> retry exhausts, error surfaced", func(t *testing.T) {
		nd := &fakeBackend{}
		c := clientWithUpdateErr(apierrors.NewConflict(gr, "fn", assert.AnError), fn("fn", fv1.ExecutorTypeNewdeploy, "u1"))
		r := newReconcilerWith(c, true, nd)

		_, err := r.Reconcile(t.Context(), req)
		require.Error(t, err)
		assert.True(t, apierrors.IsConflict(err), "bounded retry exhausts and surfaces the Conflict")
	})
}

func TestDeletionTimestampPredicate(t *testing.T) {
	now := metav1.Now()
	live := &fv1.Function{Name: "fn"}
	deleting := &fv1.Function{Name: "fn", DeletionTimestamp: &now}

	assert.True(t, deletionTimestampPredicate.Update(event.UpdateEvent{ObjectNew: deleting}),
		"must pass updates where the object is being deleted (Generation unchanged, so GenerationChangedPredicate drops them)")
	assert.False(t, deletionTimestampPredicate.Update(event.UpdateEvent{ObjectNew: live}),
		"must not pass a normal update on its own — GenerationChangedPredicate handles those")
}

func TestFunctionCleanupRetry(t *testing.T) {
	t.Parallel()
	old := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(old)}
	nd := &fakeBackend{deleteErr: assert.AnError}
	r := newReconcilerWith(crClient(), false, nd)
	r.lastReconciled.Store(req.NamespacedName, old)
	_, err := r.Reconcile(t.Context(), req)
	require.ErrorIs(t, err, assert.AnError)
	nd.deleteErr = nil
	for range 2 {
		_, err = r.Reconcile(t.Context(), req)
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"fn", "fn"}, nd.deleted)
}

func TestFunctionDeleteAfterSwitch(t *testing.T) {
	t.Parallel()
	old := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(old)}
	current := fn("fn", fv1.ExecutorTypePoolmgr, "u1")
	current.Finalizers = []string{functionFinalizer}
	c := crClient(current)
	require.NoError(t, c.Delete(t.Context(), current))
	nd := &fakeBackend{deleteErr: assert.AnError}
	pm := &fakeBackend{}
	r := newReconcilerWith(c, true, nd)
	r.backends[fv1.ExecutorTypePoolmgr] = pm
	r.lastReconciled.Store(req.NamespacedName, old)
	_, err := r.Reconcile(t.Context(), req)
	require.ErrorIs(t, err, assert.AnError)
	require.Empty(t, pm.deleted)
	require.NoError(t, c.Get(t.Context(), req.NamespacedName, current))
	require.Contains(t, current.Finalizers, functionFinalizer)
	nd.deleteErr = nil
	_, err = r.Reconcile(t.Context(), req)
	require.NoError(t, err)
	assert.Len(t, nd.deleted, 2)
	assert.Len(t, pm.deleted, 1)
	assert.True(t, apierrors.IsNotFound(c.Get(t.Context(), req.NamespacedName, current)))
}

func TestFunctionFinalizerReplacement(t *testing.T) {
	t.Parallel()
	old := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
	old.Finalizers = []string{functionFinalizer}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(old)}
	next := fn("fn", fv1.ExecutorTypeNewdeploy, "u2")
	next.Finalizers = []string{functionFinalizer}
	// A different writer completes the old deletion and recreates the name
	// after our read but before our finalizer update.
	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(old).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				if obj.GetUID() == old.UID {
					require.NoError(t, c.Update(ctx, obj, opts...))
					require.NoError(t, c.Create(ctx, next))
					return apierrors.NewConflict(fv1.SchemeGroupVersion.WithResource("functions").GroupResource(), old.Name, assert.AnError)
				}
				return c.Update(ctx, obj, opts...)
			},
		}).Build()
	require.NoError(t, c.Delete(t.Context(), old))
	r := newReconcilerWith(c, true, &fakeBackend{})
	_, err := r.Reconcile(t.Context(), req)
	require.NoError(t, err)
	got := &fv1.Function{}
	require.NoError(t, c.Get(t.Context(), req.NamespacedName, got))
	require.Equal(t, next.UID, got.UID)
	assert.Contains(t, got.Finalizers, functionFinalizer)
}

func TestFunctionCacheMiss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		readErr error
	}{
		{"live", nil},
		{"read failure", assert.AnError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(old)}
			nd := &fakeBackend{}
			r := newReconcilerWith(crClient(), false, nd)
			r.apiReader = fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(old.DeepCopy()).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if tc.readErr != nil {
							return tc.readErr
						}
						return c.Get(ctx, key, obj, opts...)
					},
				}).Build()
			r.lastReconciled.Store(req.NamespacedName, old)
			result, err := r.Reconcile(t.Context(), req)
			assert.Empty(t, nd.deleted)
			got, ok := r.lastReconciled.Load(req.NamespacedName)
			assert.True(t, ok)
			assert.Same(t, old, got)
			require.ErrorIs(t, err, tc.readErr)
			if tc.readErr == nil {
				assert.Positive(t, result.RequeueAfter)
			}
		})
	}
}

func TestFunctionFinalizerDrain(t *testing.T) {
	t.Parallel()
	f := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
	f.Finalizers = []string{functionFinalizer}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f)}
	c := crClient(f.DeepCopy())
	nd := &fakeBackend{}
	r := newReconcilerWith(c, false, nd)
	// The API starts deletion while the cache still reports a live Function.
	live := crClient(f.DeepCopy())
	require.NoError(t, live.Delete(t.Context(), f))
	r.apiReader = live
	_, err := r.Reconcile(t.Context(), req)
	require.NoError(t, err)
	assert.Empty(t, nd.reconciled)
	got := &fv1.Function{}
	require.NoError(t, c.Get(t.Context(), req.NamespacedName, got))
	assert.Contains(t, got.Finalizers, functionFinalizer)
}
