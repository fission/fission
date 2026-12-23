// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package statesvc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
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

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/statestore"
	storeclient "github.com/fission/fission/pkg/statestore/client"
	"github.com/fission/fission/pkg/statestore/httpapi"
	"github.com/fission/fission/pkg/statestore/memory"
)

func stateFn(name, ns string, sc *fv1.StateConfig) *fv1.Function {
	return &fv1.Function{
		Name: name, Namespace: ns,
		Spec: fv1.FunctionSpec{State: sc},
	}
}

func newTestReconciler(t *testing.T, objs ...client.Object) (*functionStateReconciler, client.Client, statestore.KVStore) {
	t.Helper()
	inner, err := memory.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = inner.Close() })
	kv, err := inner.KV()
	require.NoError(t, err)

	c := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(objs...).Build()
	r := &functionStateReconciler{
		logger:    logr.Discard(),
		client:    c,
		apiReader: c,
		index:     NewFunctionIndex(),
		kv:        kv,
	}
	return r, c, kv
}

func reconcile(t *testing.T, r *functionStateReconciler, name, ns string) {
	t.Helper()
	_, err := r.Reconcile(t.Context(), ctrl.Request{Name: name, Namespace: ns})
	require.NoError(t, err)
}

func seedKeys(t *testing.T, kv statestore.KVStore, ns, keyspace string, keys ...string) {
	t.Helper()
	sc := statestore.Scope{Namespace: ns, Owner: StateOwner, Keyspace: keyspace}
	for _, k := range keys {
		require.NoError(t, kv.Set(t.Context(), sc, k, []byte("v"), statestore.SetOptions{}))
	}
}

func keyCount(t *testing.T, kv statestore.KVStore, ns, keyspace string) int {
	t.Helper()
	sc := statestore.Scope{Namespace: ns, Owner: StateOwner, Keyspace: keyspace}
	kp, err := kv.List(t.Context(), sc, "", statestore.Page{})
	require.NoError(t, err)
	return len(kp.Keys)
}

func TestReconcilerAddsFinalizerAndIndexes(t *testing.T) {
	t.Parallel()
	fn := stateFn("f1", "ns", &fv1.StateConfig{})
	r, c, _ := newTestReconciler(t, fn)

	reconcile(t, r, "f1", "ns")

	assert.True(t, r.index.Known("ns", "f1"), "keyspace defaults to fn name")
	got := &fv1.Function{}
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "f1", Namespace: "ns"}, got))
	assert.Contains(t, got.Finalizers, stateFinalizer)
}

func TestReconcilerOptOutReleasesFinalizerAndIndex(t *testing.T) {
	t.Parallel()
	fn := stateFn("f1", "ns", &fv1.StateConfig{})
	fn.Finalizers = []string{stateFinalizer}
	fn.Spec.State = nil
	r, c, _ := newTestReconciler(t, fn)

	reconcile(t, r, "f1", "ns")

	assert.False(t, r.index.Known("ns", "f1"))
	got := &fv1.Function{}
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "f1", Namespace: "ns"}, got))
	assert.NotContains(t, got.Finalizers, stateFinalizer, "opt-out must never wedge a later delete")
}

func TestReconcilerPurgesKeyspaceOnDelete(t *testing.T) {
	t.Parallel()
	fn := stateFn("f1", "ns", &fv1.StateConfig{Keyspace: "carts"})
	fn.Finalizers = []string{stateFinalizer}
	r, c, kv := newTestReconciler(t, fn)
	reconcile(t, r, "f1", "ns") // index it
	seedKeys(t, kv, "ns", "carts", "a", "b", "c")

	require.NoError(t, c.Delete(t.Context(), fn))
	reconcile(t, r, "f1", "ns")

	assert.Zero(t, keyCount(t, kv, "ns", "carts"), "keyspace purged")
	got := &fv1.Function{}
	err := c.Get(t.Context(), types.NamespacedName{Name: "f1", Namespace: "ns"}, got)
	assert.True(t, client.IgnoreNotFound(err) == nil && err != nil, "finalizer released, object gone")
	assert.False(t, r.index.Known("ns", "carts"))
}

func TestReconcilerRetainAnnotationSkipsPurge(t *testing.T) {
	t.Parallel()
	fn := stateFn("f1", "ns", &fv1.StateConfig{Keyspace: "keepme"})
	fn.Finalizers = []string{stateFinalizer}
	fn.Annotations = map[string]string{AnnotationStateRetain: "true"}
	r, c, kv := newTestReconciler(t, fn)
	reconcile(t, r, "f1", "ns")
	seedKeys(t, kv, "ns", "keepme", "a", "b")

	require.NoError(t, c.Delete(t.Context(), fn))
	reconcile(t, r, "f1", "ns")

	assert.Equal(t, 2, keyCount(t, kv, "ns", "keepme"), "retained data survives delete")
}

func TestReconcilerSharedKeyspaceSkipsPurge(t *testing.T) {
	t.Parallel()
	f1 := stateFn("f1", "ns", &fv1.StateConfig{Keyspace: "shared"})
	f1.Finalizers = []string{stateFinalizer}
	f2 := stateFn("f2", "ns", &fv1.StateConfig{Keyspace: "shared"})
	r, c, kv := newTestReconciler(t, f1, f2)
	reconcile(t, r, "f1", "ns")
	reconcile(t, r, "f2", "ns")
	seedKeys(t, kv, "ns", "shared", "a")

	require.NoError(t, c.Delete(t.Context(), f1))
	reconcile(t, r, "f1", "ns")

	assert.Equal(t, 1, keyCount(t, kv, "ns", "shared"), "still claimed by f2: not purged")
	assert.True(t, r.index.Known("ns", "shared"))
}

// erroringKV wraps a KVStore and fails deletion, to exercise the purge-failure
// path that must KEEP the finalizer (never silently orphan keyspace data).
type erroringKV struct {
	statestore.KVStore
	statestore.PurgeKV
	deleteErr error
}

func (e erroringKV) DeleteMarked(context.Context, statestore.Scope, string) error {
	return e.deleteErr
}

func TestReconcilerPurgeFailureKeepsFinalizer(t *testing.T) {
	t.Parallel()
	fn := stateFn("f1", "ns", &fv1.StateConfig{Keyspace: "carts"})
	fn.Finalizers = []string{stateFinalizer}
	r, c, kv := newTestReconciler(t, fn)
	reconcile(t, r, "f1", "ns")
	seedKeys(t, kv, "ns", "carts", "a")
	purge, ok := kv.(statestore.PurgeKV)
	require.True(t, ok)
	r.kv = erroringKV{KVStore: kv, PurgeKV: purge, deleteErr: errors.New("statestore unavailable")}

	require.NoError(t, c.Delete(t.Context(), fn))
	_, err := r.Reconcile(t.Context(), ctrl.Request{Name: "f1", Namespace: "ns"})
	require.Error(t, err, "purge failure must surface so the delete retries")

	got := &fv1.Function{}
	require.NoError(t, c.Get(t.Context(), types.NamespacedName{Name: "f1", Namespace: "ns"}, got))
	assert.Contains(t, got.Finalizers, stateFinalizer, "finalizer retained so data is never silently orphaned")
	assert.Equal(t, 1, keyCount(t, kv, "ns", "carts"))
	r.kv = kv
	reconcile(t, r, fn.Name, fn.Namespace)
	assert.Zero(t, keyCount(t, kv, "ns", "carts"))
}

func TestReconcilerNotFoundDropsIndexEntry(t *testing.T) {
	t.Parallel()
	r, _, _ := newTestReconciler(t)
	r.index.Upsert(types.NamespacedName{Name: "gone", Namespace: "ns"}, &fv1.StateConfig{})
	reconcile(t, r, "gone", "ns")
	assert.False(t, r.index.Known("ns", "gone"))
}

func TestPurgeBeforeClaimantIsIndexed(t *testing.T) {
	t.Parallel()
	owner := stateFn("owner", "ns", &fv1.StateConfig{Keyspace: "shared"})
	owner.Finalizers = []string{stateFinalizer}
	other := stateFn("shared", "ns", &fv1.StateConfig{})
	r, c, kv := newTestReconciler(t, owner, other)
	seedKeys(t, kv, "ns", "shared", "order")
	require.NoError(t, c.Delete(t.Context(), owner))
	// Startup order is arbitrary. The other Function has not reconciled.
	reconcile(t, r, owner.Name, owner.Namespace)
	assert.Equal(t, 1, keyCount(t, kv, "ns", "shared"))
}

func TestLatePurgePreservesReplacement(t *testing.T) {
	t.Parallel()
	current := stateFn("owner", "ns", &fv1.StateConfig{})
	current.UID = "new"
	current.Finalizers = []string{stateFinalizer}
	r, c, kv := newTestReconciler(t, current)
	seedKeys(t, kv, "ns", "owner", "new-data")
	old := current.DeepCopy()
	old.UID = "old"
	old.DeletionTimestamp = new(metav1.Now())
	_, err := r.reconcileDeletion(t.Context(), old)
	require.NoError(t, err)
	assert.Equal(t, 1, keyCount(t, kv, "ns", "owner"))
	var got fv1.Function
	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(current), &got))
	assert.Contains(t, got.Finalizers, stateFinalizer)
}

type claimOnNextPage struct {
	statestore.PurgeKV
	statestore.KVStore
	client client.Client
	pages  int
}

func (q *claimOnNextPage) MarkForPurge(ctx context.Context, scope statestore.Scope) (string, error) {
	q.pages++
	mark, err := q.PurgeKV.MarkForPurge(ctx, scope)
	if q.pages == 2 && err == nil {
		err = q.client.Create(ctx, stateFn("next", scope.Namespace, &fv1.StateConfig{Keyspace: scope.Keyspace}))
	}
	return mark, err
}

func TestPurgeRechecksClaimantsPerPage(t *testing.T) {
	t.Parallel()
	fn := stateFn("owner", "ns", &fv1.StateConfig{})
	fn.Finalizers = []string{stateFinalizer}
	r, c, kv := newTestReconciler(t, fn)
	for i := range statestore.PurgePageSize + 1 {
		seedKeys(t, kv, "ns", "owner", strconv.Itoa(i))
	}
	purge, ok := kv.(statestore.PurgeKV)
	require.True(t, ok)
	paged := &claimOnNextPage{KVStore: kv, PurgeKV: purge, client: c}
	r.kv = paged
	require.NoError(t, c.Delete(t.Context(), fn))
	reconcile(t, r, fn.Name, fn.Namespace)
	assert.Equal(t, 2, paged.pages)
	assert.Equal(t, 1, keyCount(t, kv, "ns", "owner"))
}

type failedOwnershipReader struct{ client.Reader }

func (failedOwnershipReader) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return assert.AnError
}

func TestOwnershipLookupFailureKeepsFinalizer(t *testing.T) {
	t.Parallel()
	fn := stateFn("owner", "ns", &fv1.StateConfig{})
	fn.Finalizers = []string{stateFinalizer}
	r, c, kv := newTestReconciler(t, fn)
	seedKeys(t, kv, "ns", "owner", "data")
	require.NoError(t, c.Delete(t.Context(), fn))
	r.apiReader = failedOwnershipReader{c}
	key := client.ObjectKeyFromObject(fn)
	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.ErrorIs(t, err, assert.AnError)
	assert.Equal(t, 1, keyCount(t, kv, "ns", "owner"))
	var got fv1.Function
	require.NoError(t, c.Get(t.Context(), key, &got))
	assert.Contains(t, got.Finalizers, stateFinalizer)
}

type afterOwnershipSnapshot struct {
	client.Reader
	after func()
}

func (r *afterOwnershipSnapshot) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	err := r.Reader.List(ctx, list, opts...)
	if err == nil && r.after != nil {
		r.after()
		r.after = nil
	}
	return err
}

func TestPurgePreservesWriteAfterOwnershipSnapshot(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"overwrite", "recreate"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fn := stateFn("owner", "ns", &fv1.StateConfig{})
			fn.Finalizers = []string{stateFinalizer}
			r, c, kv := newTestReconciler(t, fn)
			scope := statestore.Scope{Namespace: "ns", Owner: StateOwner, Keyspace: "owner"}
			seedKeys(t, kv, "ns", "owner", "order")
			require.NoError(t, c.Delete(ctx, fn))
			r.apiReader = &afterOwnershipSnapshot{Reader: c, after: func() {
				require.NoError(t, c.Create(ctx, stateFn("next", "ns", &fv1.StateConfig{Keyspace: "owner"})))
				if mode == "recreate" {
					require.NoError(t, kv.Delete(ctx, scope, "order", 0))
				}
				require.NoError(t, kv.Set(ctx, scope, "order", []byte("new"), statestore.SetOptions{}))
			}}
			reconcile(t, r, fn.Name, fn.Namespace)
			got, err := kv.Get(ctx, scope, "order")
			require.NoError(t, err)
			assert.Equal(t, []byte("new"), got.Data)
		})
	}
}

func TestPurgeRequiresExplicitEmptyPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		afterPage bool
	}{
		{"oldStore", http.StatusNotFound, "404 page not found", false},
		{"missing", http.StatusOK, "{}", false},
		{"null", http.StatusOK, "null", false},
		{"nullMark", http.StatusOK, `{"mark":null}`, false},
		{"truncated", http.StatusOK, `{"mark":`, false},
		{"missingAfterPage", http.StatusOK, "{}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			fn := stateFn("owner", "ns", &fv1.StateConfig{})
			fn.Finalizers = []string{stateFinalizer}
			r, c, kv := newTestReconciler(t, fn)
			seedKeys(t, kv, "ns", "owner", "order")
			if tc.afterPage {
				for i := range statestore.PurgePageSize {
					seedKeys(t, kv, "ns", "owner", strconv.Itoa(i))
				}
			}
			require.NoError(t, c.Delete(ctx, fn))
			caps, ok := kv.(statestore.Capabilities)
			require.True(t, ok)
			handler := httpapi.NewHandler(caps)
			var requests atomic.Int32
			failAt := int32(1)
			if tc.afterPage {
				failAt = 2
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != httpapi.PathKVMarkForPurge || requests.Add(1) != failAt {
					handler.ServeHTTP(w, req)
					return
				}

				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			remote := storeclient.New(srv.URL, srv.Client())
			t.Cleanup(func() { _ = remote.Close() })
			r.kv = remote
			_, err := r.Reconcile(ctx, ctrl.Request{Name: fn.Name, Namespace: fn.Namespace})
			require.Error(t, err, "an incomplete page must keep the finalizer")
			var got fv1.Function
			require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(fn), &got))
			assert.Contains(t, got.Finalizers, stateFinalizer)
			require.Equal(t, 1, keyCount(t, kv, "ns", "owner"))

			reconcile(t, r, fn.Name, fn.Namespace)
			assert.True(t, apierrors.IsNotFound(c.Get(ctx, client.ObjectKeyFromObject(fn), &got)))
			assert.Zero(t, keyCount(t, kv, "ns", "owner"))
		})
	}
}

func TestInitialStateIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	deleting := stateFn("gone", "ns", &fv1.StateConfig{})
	deleting.Finalizers = []string{stateFinalizer}
	r, c, _ := newTestReconciler(t, deleting,
		stateFn("loose", "ns", &fv1.StateConfig{Keyspace: "shared", MaxKeys: 100}),
		stateFn("strict", "ns", &fv1.StateConfig{Keyspace: "shared", MaxKeys: 4}),
		stateFn("opted-out", "ns", nil),
		stateFn("outside", "other", &fv1.StateConfig{}))
	require.NoError(t, c.Delete(ctx, deleting))
	var ready atomic.Bool
	worker := r.withInitialIndex(c, func(ns string) bool { return ns == "ns" }, &ready)
	_, err := worker.Reconcile(ctx, ctrl.Request{})
	require.NoError(t, err)
	require.True(t, ready.Load())
	assert.True(t, r.index.Known("ns", "shared"))
	assert.Equal(t, int64(4), r.index.Resolve(statestore.Scope{Namespace: "ns", Keyspace: "shared"}).MaxKeys)
	assert.False(t, r.index.Known("ns", "gone"))
	assert.False(t, r.index.Known("ns", "opted-out"))
	assert.False(t, r.index.Known("other", "outside"))
}

type failFirstSnapshot struct {
	client.Reader
	calls atomic.Int32
}

func (f *failFirstSnapshot) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if f.calls.Add(1) == 1 {
		return assert.AnError
	}
	return f.Reader.List(ctx, list, opts...)
}

func TestInitialStateIndexRetryAndReplay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, _, _ := newTestReconciler(t, stateFn("fn", "ns", &fv1.StateConfig{Keyspace: "new"}))
	_, cache, _ := newTestReconciler(t, stateFn("fn", "ns", &fv1.StateConfig{Keyspace: "old"}))
	var ready atomic.Bool
	reads := &failFirstSnapshot{Reader: cache}
	worker := r.withInitialIndex(reads, func(string) bool { return true }, &ready)
	_, err := worker.Reconcile(ctx, ctrl.Request{})
	require.ErrorIs(t, err, assert.AnError)
	require.False(t, ready.Load())
	// A normal request can win the retry before the empty request.
	_, err = worker.Reconcile(ctx, ctrl.Request{Name: "fn", Namespace: "ns"})
	require.NoError(t, err)
	require.True(t, ready.Load())
	_, err = worker.Reconcile(ctx, ctrl.Request{})
	require.NoError(t, err)
	assert.Equal(t, int32(2), reads.calls.Load())
	assert.True(t, r.index.Known("ns", "new"))
	assert.False(t, r.index.Known("ns", "old"))
}
