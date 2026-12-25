// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils/loggerfactory"
)

func gatewayFake(t *testing.T) *fake.ClientBuilder {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, gwapiv1.Install(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&gwapiv1.HTTPRoute{})
}

func getHTTPRoute(t *testing.T, c client.Reader, namespace, name string) (*gwapiv1.HTTPRoute, error) {
	t.Helper()
	hr := &gwapiv1.HTTPRoute{}
	err := c.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: name}, hr)
	return hr, err
}

func gatewayTrigger(name string, parentRefs ...fv1.GatewayParentRef) *fv1.HTTPTrigger {
	rc := &fv1.RouteConfig{
		Provider:  fv1.RouteProviderGateway,
		Path:      "/api",
		Hostnames: []string{"demo.example.com"},
	}
	if len(parentRefs) > 0 {
		rc.Gateway = &fv1.GatewayRouteConfig{ParentRefs: parentRefs}
	}
	return &fv1.HTTPTrigger{
		Name: name, Namespace: "default",
		Spec: fv1.HTTPTriggerSpec{RelativeURL: "/" + name, Methods: []string{"GET"}, RouteConfig: rc},
	}
}

func TestGatewayProviderLifecycle(t *testing.T) {
	logger := loggerfactory.GetLogger()
	client := gatewayFake(t).Build()
	p := newGatewayRouteProvider(logger, client, nil)

	trigger := gatewayTrigger("t1", fv1.GatewayParentRef{Name: "eg", Namespace: "envoy-gateway"})

	// Create.
	require.NoError(t, p.Reconcile(t.Context(), trigger))
	hr, err := getHTTPRoute(t, client, p.namespace, "t1")
	require.NoError(t, err, "httproute must be created for a gateway trigger")
	require.Len(t, hr.Spec.ParentRefs, 1)
	assert.Equal(t, gwapiv1.ObjectName("eg"), hr.Spec.ParentRefs[0].Name)
	require.NotNil(t, hr.Spec.ParentRefs[0].Namespace)
	assert.Equal(t, gwapiv1.Namespace("envoy-gateway"), *hr.Spec.ParentRefs[0].Namespace)
	require.Len(t, hr.Spec.Hostnames, 1)
	assert.Equal(t, gwapiv1.Hostname("demo.example.com"), hr.Spec.Hostnames[0])

	// A Gateway controller owns status. A spec update must preserve it.
	hr.Status.Parents = []gwapiv1.RouteParentStatus{{ParentRef: hr.Spec.ParentRefs[0], ControllerName: "example.org/gateway"}}
	require.NoError(t, client.Status().Update(t.Context(), hr))
	stale := hr.DeepCopy()
	// Change the route path.
	trigger.Spec.RouteConfig.Path = "/v2"
	require.NoError(t, p.Reconcile(t.Context(), trigger))
	hr, err = getHTTPRoute(t, client, p.namespace, "t1")
	require.NoError(t, err)
	require.Len(t, hr.Spec.Rules, 1)
	require.Len(t, hr.Spec.Rules[0].Matches, 1)
	assert.Equal(t, "/v2", *hr.Spec.Rules[0].Matches[0].Path.Value)
	assert.Equal(t, stale.Status, hr.Status)
	require.True(t, apierrors.IsConflict(client.Update(t.Context(), stale)))

	// Switch provider to ingress -> gateway provider deletes its HTTPRoute.
	trigger.Spec.RouteConfig.Provider = fv1.RouteProviderIngress
	require.NoError(t, p.Reconcile(t.Context(), trigger))
	_, err = getHTTPRoute(t, client, p.namespace, "t1")
	assert.True(t, apierrors.IsNotFound(err), "httproute must be removed when the trigger switches away from the gateway provider")
}

func TestGatewayProviderUsesDefaultParentRefs(t *testing.T) {
	logger := loggerfactory.GetLogger()
	client := gatewayFake(t).Build()
	defaultRefs := []gwapiv1.ParentReference{{Name: "shared-gw"}}
	p := newGatewayRouteProvider(logger, client, defaultRefs)

	// Trigger lists no parentRefs of its own -> falls back to the default.
	require.NoError(t, p.Reconcile(t.Context(), gatewayTrigger("t2")))
	hr, err := getHTTPRoute(t, client, p.namespace, "t2")
	require.NoError(t, err)
	require.Len(t, hr.Spec.ParentRefs, 1)
	assert.Equal(t, gwapiv1.ObjectName("shared-gw"), hr.Spec.ParentRefs[0].Name)
}

func TestGatewayProviderNoParentRefsErrors(t *testing.T) {
	logger := loggerfactory.GetLogger()
	client := gatewayFake(t).Build()
	p := newGatewayRouteProvider(logger, client, nil)

	// No trigger parentRefs and no default -> error, no object created.
	err := p.Reconcile(t.Context(), gatewayTrigger("t3"))
	require.Error(t, err)
	_, getErr := getHTTPRoute(t, client, p.namespace, "t3")
	assert.True(t, apierrors.IsNotFound(getErr))
}

func TestGatewayProviderAnnotationDriftAndNoop(t *testing.T) {
	logger := loggerfactory.GetLogger()
	var updates int
	client := gatewayFake(t).WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			updates++
			return c.Update(ctx, obj, opts...)
		},
	}).Build()
	p := newGatewayRouteProvider(logger, client, nil)

	trigger := gatewayTrigger("ta", fv1.GatewayParentRef{Name: "eg"})
	trigger.Spec.RouteConfig.Annotations = map[string]string{"a": "1"}
	require.NoError(t, p.Reconcile(t.Context(), trigger))

	// Reconcile again with identical input -> no Update issued.
	require.NoError(t, p.Reconcile(t.Context(), trigger))
	assert.Equal(t, 0, updates, "identical reconcile must not issue an Update")

	// Change only annotations -> exactly one Update, new annotations applied.
	trigger.Spec.RouteConfig.Annotations = map[string]string{"a": "2", "b": "3"}
	require.NoError(t, p.Reconcile(t.Context(), trigger))
	assert.Equal(t, 1, updates, "annotation drift must issue exactly one Update")
	hr, err := getHTTPRoute(t, client, p.namespace, "ta")
	require.NoError(t, err)
	assert.Equal(t, "2", hr.Annotations["a"])
	assert.Equal(t, "3", hr.Annotations["b"])
}

func TestDesiredRouteProviderPrecedence(t *testing.T) {
	t.Parallel()
	// RouteConfig wins over the deprecated CreateIngress flag.
	both := &fv1.HTTPTrigger{Spec: fv1.HTTPTriggerSpec{
		CreateIngress: true,
		RouteConfig:   &fv1.RouteConfig{Provider: fv1.RouteProviderGateway},
	}}
	assert.Equal(t, fv1.RouteProviderGateway, desiredRouteProvider(both))

	legacy := &fv1.HTTPTrigger{Spec: fv1.HTTPTriggerSpec{CreateIngress: true}}
	assert.Equal(t, fv1.RouteProviderIngress, desiredRouteProvider(legacy))

	none := &fv1.HTTPTrigger{Spec: fv1.HTTPTriggerSpec{}}
	assert.Equal(t, fv1.RouteProviderType(""), desiredRouteProvider(none))
}

func TestParseDefaultParentRefs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw       string
		wantLen   int
		wantName  string
		wantNS    string
		wantErr   bool
		wantNoRef bool
	}{
		{raw: "", wantNoRef: true},
		{raw: "  ", wantNoRef: true},
		{raw: "eg", wantLen: 1, wantName: "eg"},
		{raw: "envoy-gateway/eg", wantLen: 1, wantName: "eg", wantNS: "envoy-gateway"},
		{raw: "/eg", wantErr: true},
		{raw: "ns/", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			refs, err := parseDefaultParentRefs(tc.raw)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.wantNoRef {
				assert.Empty(t, refs)
				return
			}
			require.Len(t, refs, tc.wantLen)
			assert.Equal(t, gwapiv1.ObjectName(tc.wantName), refs[0].Name)
			if tc.wantNS != "" {
				require.NotNil(t, refs[0].Namespace)
				assert.Equal(t, gwapiv1.Namespace(tc.wantNS), *refs[0].Namespace)
			} else {
				assert.Nil(t, refs[0].Namespace)
			}
		})
	}
}
