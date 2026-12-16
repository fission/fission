// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	typed "k8s.io/client-go/kubernetes/typed/discovery/v1"
)

func routeSlice(ns string, family discoveryv1.AddressType) *discoveryv1.EndpointSlice {
	return &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "executor-leader-" + strings.ToLower(string(family)),
			Namespace: ns,
			Labels: map[string]string{
				discoveryv1.LabelServiceName: "executor",
				discoveryv1.LabelManagedBy:   "executor.fission.io",
			},
		},
		AddressType: family,
	}
}

func TestExecutorRouteHandoff(t *testing.T) {
	t.Parallel()
	for _, family := range []discoveryv1.AddressType{discoveryv1.AddressTypeIPv4, discoveryv1.AddressTypeIPv6} {
		t.Run(string(family), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const ns = "control"
			slice := routeSlice(ns, family)
			name := slice.Name
			lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: executorLease, Namespace: ns}, Spec: coordinationv1.LeaseSpec{HolderIdentity: new("first_process")}}
			client := fake.NewClientset(lease, slice)
			a, err := newExecutorRoutes(client, ns, "first", "a", "10.1.0.1,fd00::1", 8888)
			require.NoError(t, err)
			b, err := newExecutorRoutes(client, ns, "second", "b", "10.1.0.2,fd00::2", 8888)
			require.NoError(t, err)
			api := &Executor{leaderElection: true}
			read := func() *discoveryv1.EndpointSlice {
				got, err := client.DiscoveryV1().EndpointSlices(ns).Get(ctx, name, metav1.GetOptions{})
				require.NoError(t, err)
				return got
			}
			check := func(r *executorRoutes, ready bool) {
				t.Helper()
				got, err := r.reconcile(ctx, api, family)
				require.NoError(t, err)
				assert.Equal(t, ready, got)
			}
			// During migration an older leader may not publish a slice.
			check(b, true)
			assert.Empty(t, read().Endpoints)
			api.isLeader.Store(true)
			check(a, false)
			assert.Empty(t, read().Endpoints)
			api.cachesSynced.Store(true)
			check(a, true)
			require.True(t, a.owns(read()))
			// A matching IP and UID do not imply that the Service can route.
			drift := read()
			drift.Endpoints[0].Conditions.Ready = new(false)
			update := func(slice *discoveryv1.EndpointSlice) {
				t.Helper()
				_, err := client.DiscoveryV1().EndpointSlices(ns).Update(ctx, slice, metav1.UpdateOptions{})
				require.NoError(t, err)
				check(a, true)
			}
			update(drift)
			assert.Equal(t, new(true), read().Endpoints[0].Conditions.Ready)
			drift = read()
			drift.Ports[0].Port = new(int32(9999))
			update(drift)
			assert.Equal(t, new(int32(8888)), read().Ports[0].Port)
			client.ClearActions()
			check(a, true)
			for _, action := range client.Actions() {
				assert.Equal(t, "get", action.GetVerb(), "stable routes need no writes")
			}
			// Helm owns creation of a missing slice. Resume publication
			// on the first successful check after it returns.
			slices := client.DiscoveryV1().EndpointSlices(ns)
			require.NoError(t, slices.Delete(ctx, name, metav1.DeleteOptions{}))
			ready, err := a.reconcile(ctx, api, family)
			require.True(t, apierrors.IsNotFound(err))
			assert.False(t, ready)
			_, err = slices.Create(ctx, routeSlice(ns, family), metav1.CreateOptions{})
			require.NoError(t, err)
			check(a, true)
			check(b, false)
			assert.True(t, a.owns(read()))
			lease.Spec.HolderIdentity = new("second_new")
			_, err = client.CoordinationV1().Leases(ns).Update(ctx, lease, metav1.UpdateOptions{})
			require.NoError(t, err)
			check(b, true)
			require.NoError(t, a.withdraw(ctx, family))
			check(a, false)
			got := read()
			require.True(t, b.owns(got))
			assert.Equal(t, []string{b.addresses[family]}, got.Endpoints[0].Addresses)
			assert.Equal(t, "second_new", got.Annotations[holderAnnotation])
			require.NoError(t, b.withdraw(ctx, family))
			assert.Empty(t, read().Endpoints)
		})
	}
}

func TestStandbyRejectsExecutorRPCs(t *testing.T) {
	t.Setenv("FISSION_INTERNAL_AUTH_SECRET", "")
	e := &Executor{leaderElection: true, logger: logr.Discard()}
	e.replicaReady.Store(true)
	handler := e.GetHandler()
	check := func(method, path string, code int) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, path, nil))
		assert.Equal(t, code, w.Code, path)
	}
	check(http.MethodGet, "/replica-readyz", 200)
	check(http.MethodGet, "/readyz", 503)
	for _, leader := range []bool{false, true} {
		e.isLeader.Store(leader)
		for _, path := range []string{"getServiceForFunction", "tapServices", "unTapService", "ensureCapacity"} {
			check(http.MethodPost, "/v2/"+path, 503)
		}
	}
	e.cachesSynced.Store(true)
	check(http.MethodGet, "/readyz", 200)
}

// Simulate an API request that only returns when its caller cancels it.
// The other family and the Lease API remain available.
type stalledRoutes struct {
	kubernetes.Interface
	typed.DiscoveryV1Interface
	typed.EndpointSliceInterface
	stalled atomic.Bool
	reads   atomic.Int32
}

func (c *stalledRoutes) DiscoveryV1() typed.DiscoveryV1Interface            { return c }
func (c *stalledRoutes) EndpointSlices(string) typed.EndpointSliceInterface { return c }
func (c *stalledRoutes) Get(ctx context.Context, name string, opts metav1.GetOptions) (*discoveryv1.EndpointSlice, error) {
	if name == "executor-leader-ipv6" && c.stalled.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if name == "executor-leader-ipv4" {
		c.reads.Add(1)
	}
	return c.EndpointSliceInterface.Get(ctx, name, opts)
}

func TestExecutorRouteTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		const ns = "control"
		lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: executorLease, Namespace: ns}, Spec: coordinationv1.LeaseSpec{HolderIdentity: new("first_process")}}
		base := fake.NewClientset(lease, routeService(ns, corev1.IPv4Protocol, corev1.IPv6Protocol), routeSlice(ns, discoveryv1.AddressTypeIPv4), routeSlice(ns, discoveryv1.AddressTypeIPv6))
		slices := base.DiscoveryV1().EndpointSlices(ns)
		client := &stalledRoutes{Interface: base, DiscoveryV1Interface: base.DiscoveryV1(), EndpointSliceInterface: slices}
		routes, err := newExecutorRoutes(client, ns, "first", "a", "10.1.0.1,fd00::1", 8888)
		require.NoError(t, err)
		api := &Executor{logger: logr.Discard(), leaderElection: true}
		api.isLeader.Store(true)
		api.cachesSynced.Store(true)
		done := make(chan struct{})
		go func() { defer close(done); routes.run(ctx, api) }()
		synctest.Wait()
		require.True(t, api.replicaReady.Load())
		client.stalled.Store(true)
		<-time.After(3*routeInterval + time.Second)
		synctest.Wait()
		assert.False(t, api.replicaReady.Load(), "a stalled API read must expire readiness")
		assert.GreaterOrEqual(t, client.reads.Load(), int32(3), "keep checking IPv4 while IPv6 stalls")
		client.stalled.Store(false)
		<-time.After(2*routeInterval + time.Second)
		synctest.Wait()
		assert.True(t, api.replicaReady.Load(), "recheck after the API recovers")
		client.stalled.Store(true)
		cancel()
		synctest.Wait()
		assert.False(t, api.replicaReady.Load())
		v4, err := slices.Get(t.Context(), "executor-leader-ipv4", metav1.GetOptions{})
		require.NoError(t, err)
		assert.Empty(t, v4.Endpoints, "IPv4 withdrawal must not wait for IPv6")
		select {
		case <-done:
		case <-time.After(routeInterval + time.Second):
			t.Fatal("withdrawal exceeded its deadline")
		}
	})
}

func routeService(ns string, families ...corev1.IPFamily) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "executor", Namespace: ns},
		Spec:       corev1.ServiceSpec{IPFamilies: families},
	}
}

func TestExecutorServiceFamilies(t *testing.T) {
	t.Parallel()
	for _, primary := range []corev1.IPFamily{corev1.IPv4Protocol, corev1.IPv6Protocol} {
		t.Run(string(primary), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				const ns = "control"
				other := corev1.IPv6Protocol
				if primary == other {
					other = corev1.IPv4Protocol
				}
				lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: executorLease, Namespace: ns}, Spec: coordinationv1.LeaseSpec{HolderIdentity: new("first_process")}}
				service := routeService(ns, primary)
				client := fake.NewClientset(lease, service, routeSlice(ns, discoveryv1.AddressType(primary)))
				routes, err := newExecutorRoutes(client, ns, "first", "a", "10.1.0.1,fd00::1", 8888)
				require.NoError(t, err)
				api := &Executor{logger: logr.Discard(), leaderElection: true}
				api.isLeader.Store(true)
				api.cachesSynced.Store(true)
				go routes.run(ctx, api)
				synctest.Wait()
				assert.True(t, api.replicaReady.Load(), "unused family has no slice")
				service.Spec.IPFamilies = append(service.Spec.IPFamilies, other)
				_, err = client.CoreV1().Services(ns).Update(ctx, service, metav1.UpdateOptions{})
				require.NoError(t, err)
				<-time.After(routeInterval)
				synctest.Wait()
				assert.False(t, api.replicaReady.Load(), "second family now required")
				_, err = client.DiscoveryV1().EndpointSlices(ns).Create(ctx, routeSlice(ns, discoveryv1.AddressType(other)), metav1.CreateOptions{})
				require.NoError(t, err)
				<-time.After(routeInterval)
				synctest.Wait()
				assert.True(t, api.replicaReady.Load(), "restored route")
				require.NoError(t, client.CoreV1().Services(ns).Delete(ctx, "executor", metav1.DeleteOptions{}))
				<-time.After(routeInterval)
				synctest.Wait()
				assert.False(t, api.replicaReady.Load(), "missing Service must expire readiness")
			})
		})
	}
}

func TestExecutorMissingPodFamily(t *testing.T) {
	t.Parallel()
	const ns = "control"
	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: executorLease, Namespace: ns}, Spec: coordinationv1.LeaseSpec{HolderIdentity: new("first_process")}}
	service := routeService(ns, corev1.IPv4Protocol, corev1.IPv6Protocol)
	client := fake.NewClientset(lease, service, routeSlice(ns, discoveryv1.AddressTypeIPv4), routeSlice(ns, discoveryv1.AddressTypeIPv6))
	routes, err := newExecutorRoutes(client, ns, "first", "a", "10.1.0.1", 8888)
	require.NoError(t, err)
	api := &Executor{logger: logr.Discard(), leaderElection: true}
	api.isLeader.Store(true)
	api.cachesSynced.Store(true)
	assert.False(t, routes.checkRoutes(t.Context(), api))
	slices := client.DiscoveryV1().EndpointSlices(ns)
	v4, err := slices.Get(t.Context(), "executor-leader-ipv4", metav1.GetOptions{})
	require.NoError(t, err)
	assert.True(t, routes.owns(v4))
	v6, err := slices.Get(t.Context(), "executor-leader-ipv6", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, v6.Endpoints)
}
