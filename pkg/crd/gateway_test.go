// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package crd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// Mapping HTTPRoutes must not require discovery or starting a manager.
func TestGatewayClientDirectRequests(t *testing.T) {
	t.Parallel()
	const base = "/apis/gateway.networking.k8s.io/v1/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case base + "namespaces/fission/httproutes/demo":
			fmt.Fprint(w, `{"kind":"HTTPRoute","apiVersion":"gateway.networking.k8s.io/v1","metadata":{"name":"demo","namespace":"fission","resourceVersion":"42"}}`)
		case base + "httproutes":
			assert.Equal(t, "triggerName=demo", r.URL.Query().Get("labelSelector"))
			fmt.Fprint(w, `{"kind":"HTTPRouteList","apiVersion":"gateway.networking.k8s.io/v1","items":[]}`)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	c, err := NewClientGeneratorWithRestConfig(&rest.Config{Host: server.URL}).GetGatewayClient()
	require.NoError(t, err)
	route := &gwapiv1.HTTPRoute{}
	require.NoError(t, c.Get(t.Context(), client.ObjectKey{Namespace: "fission", Name: "demo"}, route))
	assert.Equal(t, "42", route.ResourceVersion)
	require.NoError(t, c.List(t.Context(), &gwapiv1.HTTPRouteList{}, client.MatchingLabels{"triggerName": "demo"}))
}
