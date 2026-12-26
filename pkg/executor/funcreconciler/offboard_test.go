// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package funcreconciler

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/utils"
)

func TestFunctionOffboarding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		removeFirst bool
	}{
		{"tenant first", true}, {"function first", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			ns := &utils.NamespaceResolver{}
			f := fn("fn", fv1.ExecutorTypeNewdeploy, "u1")
			f.Namespace = "late"
			ns.AddTenant(f.Namespace)
			watch := functionWatch(ns)
			f.Finalizers = []string{functionFinalizer, "example.org/other"}
			c := crClient(f)
			key := client.ObjectKeyFromObject(f)
			nd := &fakeBackend{}
			r := newReconcilerWith(c, true, nd)
			r.tenants = ns
			r.lastReconciled.Store(key, f.DeepCopy())
			if tc.removeFirst {
				ns.RemoveTenant(f.Namespace)
			}
			require.NoError(t, c.Delete(ctx, f.DeepCopy()))
			deleting := &fv1.Function{}
			require.NoError(t, c.Get(ctx, key, deleting))
			require.True(t, watch.Update(event.UpdateEvent{ObjectOld: f, ObjectNew: deleting}))
			ns.RemoveTenant(f.Namespace)
			assert.True(t, watch.Create(event.CreateEvent{Object: deleting}), "restart must replay deletion")
			assert.False(t, watch.Create(event.CreateEvent{Object: f}))
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			require.NoError(t, err)
			got := &fv1.Function{}
			require.NoError(t, c.Get(ctx, key, got))
			assert.Equal(t, []string{"example.org/other"}, got.Finalizers)
			assert.False(t, watch.Create(event.CreateEvent{Object: got}))
			assert.Empty(t, nd.reconciled)
			assert.Empty(t, nd.deleted)
			_, cached := r.lastReconciled.Load(key)
			assert.False(t, cached)
		})
	}
}

func TestFunctionOffboardGuards(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := fn("fn", fv1.ExecutorTypeNewdeploy, "old")
	f.Namespace = "late"
	f.Finalizers = []string{functionFinalizer}
	c := crClient(f)
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(f)}
	nd := &fakeBackend{}
	r := newReconcilerWith(c, true, nd)
	r.tenants = &utils.NamespaceResolver{}
	// A queue entry from before offboarding must not create a workload.
	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Empty(t, nd.reconciled)
	require.NoError(t, c.Delete(ctx, f))
	r.apiReader = fake.NewClientBuilder().WithScheme(scheme.Scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return assert.AnError
		},
	}).Build()
	_, err = r.Reconcile(ctx, req)
	require.ErrorIs(t, err, assert.AnError)
	// Tenant names need not match the target namespace.
	tenant := &fv1.FissionTenant{ObjectMeta: metav1.ObjectMeta{Name: "other-name"}, Spec: fv1.FissionTenantSpec{Namespace: f.Namespace}}
	require.NoError(t, c.Create(ctx, tenant))
	r.apiReader = c
	result, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Positive(t, result.RequeueAfter)
	got := &fv1.Function{}
	require.NoError(t, c.Get(ctx, req.NamespacedName, got))
	assert.Equal(t, []string{functionFinalizer}, got.Finalizers)
	assert.Empty(t, nd.deleted)
	r.tenants.AddTenant(f.Namespace)
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, []string{"fn"}, nd.deleted)
}
