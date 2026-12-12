// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package common_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils"
	"github.com/fission/fission/test/integration/framework"
)

// TestMCPToolsListAndCall exercises the RFC-0011 Part A MCP path end-to-end
// against a real Node.js runtime: a function created with --expose-as-mcp is
// (1) advertised by tools/list with its declared description and input schema,
// and (2) callable via tools/call, returning the same body as a direct
// invocation on the router internal listener.
//
// The MCP subsystem is enabled in the kind/kind-ci skaffold profiles; the
// framework reaches it through the mcp.fission route (in-process port-forward,
// or the FISSION_MCP_BASE_URL override). The test skips when the endpoint is
// unreachable (MCP off in this install) — CI guards against that skip going
// silent by gating on deploy/mcp before the suite runs. In CI the server runs
// in pass-through auth mode (authentication disabled), so no bearer token is
// needed; per-namespace JWT scoping is covered by the pkg/mcp unit tests.
func TestMCPToolsListAndCall(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	f := framework.Connect(t)
	image := f.Images().RequireNode(t)

	requireMCPReachable(t, ctx, f)

	ns := f.NewTestNamespace(t)
	envName := "nodejs-mcp-" + ns.ID
	ns.CreateEnv(t, ctx, framework.EnvOptions{Name: envName, Image: image})

	fnName := "mcp-hello-" + ns.ID
	toolName := fnName // explicit, unique across the cluster-wide registry
	schemaFile := framework.WriteTestData(t, "mcp/schema.json")
	ns.CreateFunction(t, ctx, framework.FunctionOptions{
		Name:            fnName,
		Env:             envName,
		Code:            framework.WriteTestData(t, "nodejs/hello/hello.js"),
		ExposeAsMCP:     true,
		ToolDescription: "greets the caller",
		ToolName:        toolName,
		ToolInputSchema: schemaFile,
	})
	ns.WaitForFunction(t, ctx, fnName)

	session := connectMCP(t, ctx, f)
	defer func() { _ = session.Close() }()

	// tools/list eventually includes our tool (the reconciler registers it
	// asynchronously after the Function is observed).
	t.Run("tools/list advertises the function", func(t *testing.T) {
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			res, err := session.ListTools(ctx, nil)
			if !assert.NoError(c, err) {
				return
			}
			tool := findTool(res.Tools, toolName)
			if !assert.NotNil(c, tool, "tool %q should be listed", toolName) {
				return
			}
			assert.Equal(c, "greets the caller", tool.Description)
			assert.Contains(c, schemaTypes(c, tool), "name", "advertised input schema should carry our property")
		}, 90*time.Second, 3*time.Second)
	})

	// tools/call returns the same body as a direct internal-listener invocation.
	t.Run("tools/call invokes the function", func(t *testing.T) {
		// utils.UrlForFunction folds the default namespace, matching the route the
		// router registers (and what the MCP proxy targets). Poll until the
		// function is warm so the comparison body isn't a cold-start error.
		direct := f.Router(t).PostEventually(t, ctx, utils.UrlForFunction(fnName, ns.Name),
			"application/json", []byte(`{"name":"world"}`), framework.BodyContains("hello"))

		require.EventuallyWithT(t, func(c *assert.CollectT) {
			res, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      toolName,
				Arguments: map[string]any{"name": "world"},
			})
			if !assert.NoError(c, err) {
				return
			}
			if !assert.False(c, res.IsError, "tool call should succeed: %s", callText(res)) {
				return
			}
			assert.Equal(c, strings.TrimSpace(direct), strings.TrimSpace(callText(res)),
				"tools/call body should match a direct internal-listener invocation")
		}, 90*time.Second, 3*time.Second)
	})
}

// TestMCPStreamingToolCall exercises the streaming tools/call path end-to-end:
// a function created with BOTH --streaming and --expose-as-mcp, called with an
// MCP progress token, must deliver its output as progress notifications whose
// concatenation equals the final buffered result. (The Node env returns a
// single body, so this asserts delivery and content equality, not multi-chunk
// incrementality — that is covered by the pkg/mcp unit and wire tests.)
func TestMCPStreamingToolCall(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()

	f := framework.Connect(t)
	image := f.Images().RequireNode(t)

	requireMCPReachable(t, ctx, f)

	ns := f.NewTestNamespace(t)
	envName := "nodejs-mcpstream-" + ns.ID
	ns.CreateEnv(t, ctx, framework.EnvOptions{Name: envName, Image: image})

	fnName := "mcp-stream-" + ns.ID
	toolName := fnName
	ns.CreateFunction(t, ctx, framework.FunctionOptions{
		Name:            fnName,
		Env:             envName,
		Code:            framework.WriteTestData(t, "nodejs/hello/hello.js"),
		Streaming:       true,
		ExposeAsMCP:     true,
		ToolDescription: "greets the caller, streamed",
		ToolName:        toolName,
	})
	ns.WaitForFunction(t, ctx, fnName)

	// Progress notifications are keyed by token so a retried attempt (cold
	// start, route propagation) can't mix its chunks with a previous one's.
	var mu sync.Mutex
	byToken := map[string][]string{}
	client := mcp.NewClient(&mcp.Implementation{Name: "fission-it", Version: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			tok := fmt.Sprint(req.Params.ProgressToken)
			mu.Lock()
			defer mu.Unlock()
			byToken[tok] = append(byToken[tok], req.Params.Message)
		},
	})
	transport := &mcp.StreamableClientTransport{
		Endpoint:   f.MCPBaseURL() + "/mcp",
		HTTPClient: f.HTTPClient(),
	}
	session, err := client.Connect(ctx, transport, nil)
	require.NoError(t, err, "connect MCP client to %s", f.MCPBaseURL())
	defer func() { _ = session.Close() }()

	var final, finalToken string
	attempt := 0
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		attempt++
		token := fmt.Sprintf("it-progress-%d", attempt)
		params := &mcp.CallToolParams{Name: toolName, Arguments: map[string]any{"name": "world"}}
		params.SetProgressToken(token)
		res, err := session.CallTool(ctx, params)
		if !assert.NoError(c, err) {
			return
		}
		if !assert.False(c, res.IsError, "tool call should succeed: %s", callText(res)) {
			return
		}
		final, finalToken = callText(res), token
		assert.Contains(c, final, "hello")
	}, 90*time.Second, 3*time.Second)

	// Notifications are asynchronous; the tail may land after CallTool returns.
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		mu.Lock()
		defer mu.Unlock()
		msgs := byToken[finalToken]
		if !assert.NotEmpty(c, msgs, "streaming tool call with a progress token must emit progress") {
			return
		}
		assert.Equal(c, final, strings.Join(msgs, ""),
			"progress chunks must concatenate to the final result")
	}, 30*time.Second, time.Second)
}

// requireMCPReachable skips the test when the MCP endpoint isn't serving (MCP
// disabled in this install). A short first probe distinguishes "not installed"
// (typed target-not-found — skip fast) from "warming"; only the latter earns
// the generous deadline a cold in-process port-forward needs (Service lookup +
// pod resolution + SPDY tunnel through a possibly-loaded apiserver).
func requireMCPReachable(t *testing.T, ctx context.Context, f *framework.Framework) {
	t.Helper()
	base := f.MCPBaseURL()
	probe := func(timeout time.Duration) (int, error) {
		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/healthz", nil)
		require.NoError(t, err)
		resp, err := f.HTTPClient().Do(req)
		if err != nil {
			return 0, err
		}
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}
	status, err := probe(5 * time.Second)
	if framework.IsTargetMissing(err) {
		t.Skipf("MCP not installed (svc/mcp absent); skipping: %v", err)
	}
	if err != nil {
		status, err = probe(30 * time.Second)
	}
	if err != nil {
		t.Skipf("MCP endpoint %s not reachable (%v); skipping", base, err)
	}
	if status != http.StatusOK {
		t.Skipf("MCP endpoint %s returned %d; skipping", base, status)
	}
}

func connectMCP(t *testing.T, ctx context.Context, f *framework.Framework) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "fission-it", Version: "test"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: f.MCPBaseURL() + "/mcp",
		// The endpoint host is a portless route name; resolve it through
		// the framework registry.
		HTTPClient: f.HTTPClient(),
	}
	session, err := client.Connect(ctx, transport, nil)
	require.NoError(t, err, "connect MCP client to %s", f.MCPBaseURL())
	return session
}

func findTool(tools []*mcp.Tool, name string) *mcp.Tool {
	for _, t := range tools {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// schemaTypes returns the property names declared in a tool's input schema.
func schemaTypes(c *assert.CollectT, tool *mcp.Tool) []string {
	raw, err := json.Marshal(tool.InputSchema)
	if !assert.NoError(c, err) {
		return nil
	}
	var parsed struct {
		Properties map[string]any `json:"properties"`
	}
	if !assert.NoError(c, json.Unmarshal(raw, &parsed)) {
		return nil
	}
	keys := make([]string, 0, len(parsed.Properties))
	for k := range parsed.Properties {
		keys = append(keys, k)
	}
	return keys
}

func callText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// An alias can roll back to a version published before MCP opt-in.
// Only the alias changes during rollback and recovery.
func TestMCPAliasWithdrawal(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	f := framework.Connect(t)
	image := f.Images().RequireNode(t)
	requireMCPReachable(t, ctx, f)
	af := newAliasFixture(t, f, "mcpalias", "prod")
	af.publishTwoVersions(t, ctx, image, framework.FunctionOptions{
		Code: writeNodeReturning(t, "v1", "old"),
	}, "--code", writeNodeReturning(t, "v2", "current"), "--expose-as-mcp", "--tool-name", af.FnName, "--tool-description", "published")
	af.createAlias(t, ctx, af.V2Name)
	// Give the live tool a distinct description to detect a fallback.
	patch := fmt.Appendf(nil, `{"spec":{"tool":{"alias":%q,"description":"live"}}}`, af.AliasName)
	_, err := f.FissionClient().CoreV1().Functions(af.ns.Name).Patch(ctx, af.FnName, types.MergePatchType, patch, metav1.PatchOptions{})
	require.NoError(t, err)
	session := connectMCP(t, ctx, f)
	defer func() { _ = session.Close() }()
	check := func(visible bool) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			list, err := session.ListTools(ctx, nil)
			if !assert.NoError(c, err) {
				return
			}
			tool := findTool(list.Tools, af.FnName)
			if !visible {
				assert.Nil(c, tool)
				return
			}
			if assert.NotNil(c, tool) {
				assert.Equal(c, "published", tool.Description)
			}
		}, 90*time.Second, time.Second)
	}
	check(true)
	for _, version := range []string{af.V1Name, af.V2Name} {
		af.ns.CLICaptureStdout(t, ctx, "alias", "update", "--name", af.AliasName, "--version", version)
		check(version == af.V2Name)
	}
}

// Only the owner changes. The waiting Function must recover without a spec edit.
func TestMCPToolNameHandoff(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	f := framework.Connect(t)
	image := f.Images().RequireNode(t)
	requireMCPReachable(t, ctx, f)
	ns := f.NewTestNamespace(t)
	env, tool := "node-handoff-"+ns.ID, "shared-"+ns.ID
	ns.CreateEnv(t, ctx, framework.EnvOptions{Name: env, Image: image})
	owner, waiting := "aaa-"+ns.ID, "zzz-"+ns.ID
	for _, name := range []string{owner, waiting} {
		ns.CreateFunction(t, ctx, framework.FunctionOptions{Name: name, Env: env, Code: framework.WriteTestData(t, "nodejs/hello/hello.js"), ExposeAsMCP: true, ToolName: tool, ToolDescription: name})
	}
	session := connectMCP(t, ctx, f)
	t.Cleanup(func() { _ = session.Close() })
	fns := f.FissionClient().CoreV1().Functions(ns.Name)
	check := func(want string) {
		t.Helper()
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			list, err := session.ListTools(ctx, nil)
			if !assert.NoError(c, err) {
				return
			}
			entry := findTool(list.Tools, tool)
			if assert.NotNil(c, entry) {
				assert.Equal(c, want, entry.Description)
			}
			for _, name := range []string{owner, waiting} {
				fn, err := fns.Get(ctx, name, metav1.GetOptions{})
				if !assert.NoError(c, err) {
					continue
				}
				cond := meta.FindStatusCondition(fn.Status.Conditions, fv1.FunctionConditionToolExposed)
				switch {
				case name == want:
					assert.True(c, meta.IsStatusConditionTrue(fn.Status.Conditions, fv1.FunctionConditionToolExposed))
				case name == owner:
					assert.Nil(c, cond)
				case assert.NotNil(c, cond):
					assert.Equal(c, fv1.FunctionReasonToolNameConflict, cond.Reason)
				}
			}
		}, 30*time.Second, time.Second)
	}
	check(owner)
	_, err := fns.Patch(ctx, owner, types.MergePatchType, []byte(`{"spec":{"tool":null}}`), metav1.PatchOptions{})
	require.NoError(t, err)
	check(waiting)
}
