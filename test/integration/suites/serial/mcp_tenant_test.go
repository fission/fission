// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package serial_test

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/fission/fission/test/integration/framework"
)

// The serial suite owns tenant changes. Stage a second Function between
// disable and re-enable, while the namespace and its Environment still exist.
func TestMCPDynamicTenant(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)
	f := framework.Connect(t)
	if !f.DynamicNamespacesEnabled(t, ctx) {
		t.Skip("requires dynamic tenancy")
	}
	_, err := f.KubeClient().CoreV1().Services(f.FissionNamespace()).Get(ctx, "mcp", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		t.Skip("MCP service is disabled")
	}
	require.NoError(t, err)
	image := f.Images().RequirePython(t)
	sdk := mcp.NewClient(&mcp.Implementation{Name: "tenant-test", Version: "0"}, nil)
	session, err := sdk.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: f.MCPBaseURL() + "/mcp", HTTPClient: f.HTTPClient()}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	ns := f.NewTestNamespaceIn(t, ctx, "mcp-tenant-"+framework.RandomID())
	env := "py-" + ns.ID
	ns.CreateEnv(t, ctx, framework.EnvOptions{Name: env, Image: image, Poolsize: 1})
	create := func(name string) {
		t.Helper()
		ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: name, Env: env, Code: framework.WriteTestData(t, "python/hello/hello.py"), ExposeAsMCP: true, ToolName: name, ToolDescription: name})
	}
	listed := func(name string) (bool, error) {
		list, err := session.ListTools(ctx, nil)
		if err != nil {
			return false, err
		}
		for _, tool := range list.Tools {
			if tool.Name == name {
				return true, nil
			}
		}
		return false, nil
	}
	wait := func(name string, want bool) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			found, err := listed(name)
			assert.NoError(c, err)
			assert.Equal(c, want, found)
		}, 30*time.Second, time.Second)
	}
	first, second := "first-"+ns.ID, "second-"+ns.ID
	create(first)
	ns.EnableTenant(t, ctx)
	f.WaitForTenantReady(t, ctx, ns.Name)
	wait(first, true)
	fns := f.FissionClient().CoreV1().Functions(ns.Name)
	require.NoError(t, fns.Delete(ctx, first, metav1.DeleteOptions{}))
	require.Eventually(t, func() bool { _, err := fns.Get(ctx, first, metav1.GetOptions{}); return apierrors.IsNotFound(err) }, time.Minute, time.Second)
	wait(first, false)
	ns.DisableTenant(t, ctx)
	f.WaitForTenantOffboarded(t, ctx, ns.Name)
	create(second)
	require.Never(t, func() bool {
		found, err := listed(second)
		assert.NoError(t, err)
		return found
	}, 5*time.Second, 250*time.Millisecond, "staged tool must remain absent while the tenant is disabled")
	ns.EnableTenant(t, ctx)
	f.WaitForTenantReady(t, ctx, ns.Name)
	wait(second, true)
}
