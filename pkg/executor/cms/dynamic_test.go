// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cms

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/metadata/fake"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/fission/fission/pkg/utils"
)

func TestTenantWatches(t *testing.T) {
	t.Parallel()
	mc := fake.NewSimpleMetadataClient(runtime.NewScheme())
	ns := &utils.NamespaceResolver{}
	ns.AddTenant("seed")
	ns.AddTenant("late")
	ns.AddTenant("")
	queues := map[schema.GroupVersionResource]*configWatch{mapsResource: newConfigWatch(), secretsResource: newConfigWatch()}
	w := &tenantWatches{resolver: ns, client: mc, seeded: map[string]string{"seed": "seed"}, queues: queues}
	key := ctrl.Request{NamespacedName: types.NamespacedName{Namespace: "late", Name: "config"}}
	obj := &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: "late", Name: "config", ResourceVersion: "1", Annotations: map[string]string{"example.org/data": "omit"}}}
	for resource := range queues {
		require.NoError(t, mc.Tracker().Create(resource, obj.DeepCopy(), "late"))
	}
	assert.False(t, w.syncTenants())
	require.Empty(t, mc.Actions())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.Start(ctx) }()
	for resource, q := range queues {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			m, handled, err := w.lookup(key, resource)
			require.NoError(c, err)
			require.True(c, handled)
			require.NotNil(c, m)
			assert.Equal(c, "1", m.ResourceVersion)
		}, 5*time.Second, 10*time.Millisecond)
		q.mu.Lock()
		assert.Empty(t, q.pending)
		q.mu.Unlock()
		updated := obj.DeepCopy()
		updated.ResourceVersion = "2"
		require.NoError(t, mc.Tracker().Update(resource, updated, "late"))
		require.Eventually(t, func() bool {
			q.mu.Lock()
			defer q.mu.Unlock()
			_, ok := q.pending[key]
			return ok
		}, 5*time.Second, 10*time.Millisecond)
		m, _, err := w.lookup(key, resource)
		require.NoError(t, err)
		require.NotNil(t, m)
		assert.Equal(t, "2", m.ResourceVersion)
	}
	for _, action := range mc.Actions() {
		assert.Equal(t, "late", action.GetNamespace())
	}
	assert.False(t, w.syncTenants())
	ns.RemoveTenant("late")
	assert.False(t, w.syncTenants())
	m, handled, err := w.lookup(key, secretsResource)
	require.NoError(t, err)
	assert.True(t, handled)
	assert.Nil(t, m)
	ns.AddTenant("late")
	assert.False(t, w.syncTenants())
	cancel()
	require.NoError(t, <-done)
	assert.Empty(t, w.active)
}
