// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	clientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

func TestForeignRoutesSurviveReconcile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		labels map[string]string
	}{
		{"unmanaged", nil},
		{"other tenant", map[string]string{"triggerName": "demo", "triggerNamespace": "other", "functionName": "fn"}},
		{"partial labels", map[string]string{"triggerName": "demo", "triggerNamespace": "default"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			meta := metav1.ObjectMeta{Name: "demo", Namespace: podNamespace, Labels: tc.labels, UID: "original", ResourceVersion: "1"}
			kube := fake.NewClientset(&networkingv1.Ingress{ObjectMeta: meta})
			gw := gatewayFake(t).WithObjects(&gwapiv1.HTTPRoute{ObjectMeta: meta}).Build()
			ingress := newIngressRouteProvider(logr.Discard(), kube)
			gateway := newGatewayRouteProvider(logr.Discard(), gw, nil)
			tr := gatewayTrigger("demo", fv1.GatewayParentRef{Name: "shared"})
			assert.Error(t, gateway.Reconcile(t.Context(), tr))
			tr.Spec.RouteConfig.Provider = fv1.RouteProviderIngress
			assert.Error(t, ingress.Reconcile(t.Context(), tr))
			tr.Spec.RouteConfig = nil
			require.NoError(t, ingress.Reconcile(t.Context(), tr))
			require.NoError(t, gateway.Reconcile(t.Context(), tr))
			ing, err := kube.NetworkingV1().Ingresses(podNamespace).Get(t.Context(), "demo", metav1.GetOptions{})
			assert.NoError(t, err)
			if ing != nil {
				assert.Equal(t, meta, ing.ObjectMeta)
			}
			route, err := getHTTPRoute(t, gw, podNamespace, "demo")
			assert.NoError(t, err)
			if route != nil {
				assert.Equal(t, meta, route.ObjectMeta)
			}
		})
	}
}

func TestIngressCleanupAfterDelayedCreate(t *testing.T) {
	t.Setenv("FISSION_TENANCY_MODE", "cluster")
	key := types.NamespacedName{Name: "demo", Namespace: "tenant-a"}
	obj := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{
		Name: key.Name, Namespace: podNamespace, UID: "seen", ResourceVersion: "12",
		Labels: map[string]string{"triggerName": key.Name, "triggerNamespace": key.Namespace, "functionName": "original"},
	}}
	kube := fake.NewClientset(obj.DeepCopy())
	cache := clientfake.NewClientBuilder().WithScheme(routerScheme).Build()
	p := newIngressRouteProvider(logr.Discard(), kube)
	p.cache = cache
	require.NoError(t, p.DeleteForTrigger(t.Context(), key))
	assert.Empty(t, kube.Actions(), "a cache miss must issue no Kubernetes requests")

	require.NoError(t, cache.Create(t.Context(), &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{
		Name: key.Name, Namespace: podNamespace, UID: "seen", Labels: obj.Labels,
	}}))
	observed := &networkingv1.Ingress{}
	require.NoError(t, cache.Get(t.Context(), types.NamespacedName{Namespace: podNamespace, Name: key.Name}, observed))
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request]())
	defer q.ShutDown()
	enqueueIngressOwner(t.Context(), event.TypedCreateEvent[*networkingv1.Ingress]{Object: observed}, q)
	require.Equal(t, 1, q.Len())
	req, closed := q.Get()
	require.False(t, closed)
	defer q.Done(req)
	assert.Equal(t, key, req.NamespacedName)
	require.NoError(t, p.DeleteForTrigger(t.Context(), req.NamespacedName))
	actions := kube.Actions()
	require.Len(t, actions, 1)
	require.Equal(t, "delete", actions[0].GetVerb())
	action, ok := actions[0].(ktesting.DeleteAction)
	require.True(t, ok)
	pre := action.GetDeleteOptions().Preconditions
	require.NotNil(t, pre)
	assert.Equal(t, &observed.UID, pre.UID)
	assert.Equal(t, &observed.ResourceVersion, pre.ResourceVersion)
}

func TestIngressWatchScope(t *testing.T) {
	for _, mode := range []endpointSliceCacheMode{endpointSliceCacheOff, endpointSliceCacheOn} {
		opts := routerCacheOptions(mode)
		found := false
		for obj, filter := range opts.ByObject {
			if _, ok := obj.(*networkingv1.Ingress); !ok {
				continue
			}
			found = true
			require.Len(t, filter.Namespaces, 1)
			assert.Contains(t, filter.Namespaces, podNamespace)
			assert.False(t, filter.Label.Matches(labels.Set{"triggerName": "t"}))
			assert.True(t, filter.Label.Matches(labels.Set{"triggerName": "t", "triggerNamespace": "ns", "functionName": ""}))
		}
		assert.True(t, found)
	}
}
