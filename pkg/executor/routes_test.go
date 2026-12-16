// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package executor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	coordinationv1 "k8s.io/api/coordination/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestExecutorRouteHandoff(t *testing.T) {
	t.Parallel()
	for _, family := range []discoveryv1.AddressType{discoveryv1.AddressTypeIPv4, discoveryv1.AddressTypeIPv6} {
		t.Run(string(family), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const ns = "control"
			name := "executor-leader-" + strings.ToLower(string(family))
			slice := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{discoveryv1.LabelServiceName: "executor", discoveryv1.LabelManagedBy: "executor.fission.io"}}, AddressType: family}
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
