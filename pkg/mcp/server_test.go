// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/golang-jwt/jwt/v4"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	reg := NewRegistry()
	reg.Upsert(entry("ns-a", "fn1", "tool-a"))
	reg.Upsert(entry("ns-b", "fn2", "tool-b"))
	return NewServer(reg, NewProxy("http://router-internal", nil, logr.Discard(), 0), NewAuthorizer([]byte("k")), logr.Discard())
}

func TestServerToolVisible(t *testing.T) {
	t.Parallel()
	s := testServer(t)

	assert.True(t, s.toolVisible("tool-a", AuthScope{Namespaces: []string{"ns-a"}}))
	assert.False(t, s.toolVisible("tool-b", AuthScope{Namespaces: []string{"ns-a"}}))
	assert.True(t, s.toolVisible("tool-b", AuthScope{Wildcard: true}))
	assert.False(t, s.toolVisible("does-not-exist", AuthScope{Wildcard: true}))
}

func TestServerFilterTools(t *testing.T) {
	t.Parallel()
	s := testServer(t)
	all := []*mcp.Tool{{Name: "tool-a"}, {Name: "tool-b"}}

	scoped := s.filterTools(all, AuthScope{Namespaces: []string{"ns-a"}})
	assert.Len(t, scoped, 1)
	assert.Equal(t, "tool-a", scoped[0].Name)

	wild := s.filterTools([]*mcp.Tool{{Name: "tool-a"}, {Name: "tool-b"}}, AuthScope{Wildcard: true})
	assert.Len(t, wild, 2)
}

// TestServerHTTPHandlerLoopbackHostOverLoopback pins the client contract the
// SDK's DNS-rebinding protection imposes: port-forwarded traffic reaches the
// pod via loopback, so clients must present a loopback Host header — which is
// then accepted. (A non-loopback Host over loopback is rejected 403 by the
// SDK; the integration framework satisfies this via a per-route Host rewrite.)
func TestServerHTTPHandlerLoopbackHostOverLoopback(t *testing.T) {
	t.Parallel()
	// Pass-through authorizer (nil key): authz is not what's under test.
	s := NewServer(NewRegistry(), NewProxy("http://router-internal", nil, logr.Discard(), 0), NewAuthorizer(nil), logr.Discard())
	srv := httptest.NewServer(s.HTTPHandler())
	t.Cleanup(srv.Close)

	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`
	do := func(host string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader(body))
		require.NoError(t, err)
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		return resp.StatusCode
	}

	assert.Equal(t, http.StatusOK, do("127.0.0.1"),
		"loopback Host over a loopback connection must be accepted")
	assert.Equal(t, http.StatusForbidden, do("mcp.fission"),
		"non-loopback Host over a loopback connection is rejected by the SDK's DNS-rebinding protection (clients behind forwards must present a loopback Host)")
}

// TestServerStreamingToolCall drives the full wire: a streaming-enabled tool
// whose backing function writes two flushed chunks, called through a real SDK
// client over the streamable HTTP transport. With a progress token the chunks
// arrive as progress notifications AND the final result is intact; without a
// token nothing is streamed (spec: progress notifications require a token).
func TestServerStreamingToolCall(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	fnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// SAFETY: httptest.Server hands handlers a ResponseWriter that implements http.Flusher.
		f := w.(http.Flusher)
		_, _ = w.Write([]byte("hello "))
		f.Flush()
		select {
		case <-release: // first notification observed client-side
		case <-time.After(10 * time.Second): // fail-safe: don't wedge the suite
		}
		_, _ = w.Write([]byte("world"))
	}))
	t.Cleanup(fnSrv.Close)

	reg := NewRegistry()
	e := entry("ns-a", "fn1", "stream-tool")
	e.Streaming = true
	reg.Upsert(e)
	s := NewServer(reg, NewProxy(fnSrv.URL, nil, logr.Discard(), 0), NewAuthorizer(nil), logr.Discard())
	s.ApplyToolDelta([]ToolEntry{e}, nil) // what the reconciler does on upsert
	srv := httptest.NewServer(s.HTTPHandler())
	t.Cleanup(srv.Close)

	var mu sync.Mutex
	var msgs []string
	var once sync.Once
	client := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			msgs = append(msgs, req.Params.Message)
			mu.Unlock()
			once.Do(func() { close(release) })
		},
	})
	sess, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	params := &mcp.CallToolParams{Name: "stream-tool"}
	params.SetProgressToken("tok-1")
	res, err := sess.CallTool(t.Context(), params)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.False(t, res.IsError)
	require.Len(t, res.Content, 1)
	// SAFETY: the proxy returns function output as a single *mcp.TextContent.
	assert.Equal(t, "hello world", res.Content[0].(*mcp.TextContent).Text)

	// Notifications are asynchronous: the tail chunk may still be in flight
	// when CallTool returns.
	assert.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(msgs, "") == "hello world"
	}, 5*time.Second, 10*time.Millisecond, "progress messages must concatenate to the final text")

	mu.Lock()
	seen := len(msgs)
	mu.Unlock()

	// Without a progress token the same tool call must stay fully buffered.
	res, err = sess.CallTool(t.Context(), &mcp.CallToolParams{Name: "stream-tool"})
	require.NoError(t, err)
	require.False(t, res.IsError)
	// SAFETY: the proxy returns function output as a single *mcp.TextContent.
	assert.Equal(t, "hello world", res.Content[0].(*mcp.TextContent).Text)
	mu.Lock()
	assert.Equal(t, seen, len(msgs), "token-less call must not emit progress")
	mu.Unlock()
}

// TestServerHTTPHandlerStateless pins the SEP-2567 stateless transport
// contract that makes mcp.replicas > 1 behind a plain ClusterIP correct: a
// legacy initialize gets no Mcp-Session-Id back, and the session-bound
// standalone GET / DELETE are 405. A future SDK bump that silently flips
// the transport back to stateful would break the multi-replica story without
// this test.
func TestServerHTTPHandlerStateless(t *testing.T) {
	t.Parallel()
	s := NewServer(NewRegistry(), NewProxy("http://router-internal", nil, logr.Discard(), 0), NewAuthorizer(nil), logr.Discard())
	srv := httptest.NewServer(s.HTTPHandler())
	t.Cleanup(srv.Close)

	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader(body))
	require.NoError(t, err)
	req.Host = "127.0.0.1"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, resp.Header.Get("Mcp-Session-Id"), "stateless transport must not issue session ids")

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL, nil)
		require.NoError(t, err)
		req.Host = "127.0.0.1"
		req.Header.Set("Accept", "text/event-stream")
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode, "%s is session-bound and must be 405 in stateless mode", method)
	}
}

// TestServerStreamingToolCallAuthenticated is the authz-enabled twin of the
// streaming wire test: with a real signing key, the bearer token's TokenInfo
// must reach callTool on the stateless transport's transient per-request
// sessions (scope enforcement is the security control; if it silently
// stopped propagating, every call would 401 — visible, but only if a test
// exercises JWT over the wire), and an out-of-scope token must be refused.
func TestServerStreamingToolCallAuthenticated(t *testing.T) {
	t.Parallel()
	fnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello world"))
	}))
	t.Cleanup(fnSrv.Close)

	key := []byte("wire-test-signing-key")
	reg := NewRegistry()
	e := entry("ns-a", "fn1", "auth-stream-tool")
	e.Streaming = true
	reg.Upsert(e)
	s := NewServer(reg, NewProxy(fnSrv.URL, nil, logr.Discard(), 0), NewAuthorizer(key), logr.Discard())
	s.ApplyToolDelta([]ToolEntry{e}, nil)
	srv := httptest.NewServer(s.HTTPHandler())
	t.Cleanup(srv.Close)

	connect := func(t *testing.T, namespaces string) *mcp.ClientSession {
		t.Helper()
		tok := mintToken(t, key, jwt.MapClaims{"sub": "agent", "allowed_namespaces": namespaces, "exp": time.Now().Add(time.Hour).Unix()})
		client := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil)
		sess, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint:   srv.URL,
			HTTPClient: &http.Client{Transport: bearerTransport{token: tok, next: http.DefaultTransport}},
		}, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = sess.Close() })
		return sess
	}

	t.Run("in-scope token streams and returns the result", func(t *testing.T) {
		sess := connect(t, "ns-a")
		params := &mcp.CallToolParams{Name: "auth-stream-tool"}
		params.SetProgressToken("tok-auth")
		res, err := sess.CallTool(t.Context(), params)
		require.NoError(t, err)
		require.False(t, res.IsError)
		// SAFETY: the proxy returns function output as a single *mcp.TextContent.
		assert.Equal(t, "hello world", res.Content[0].(*mcp.TextContent).Text)
	})

	t.Run("out-of-scope token is refused as tool-not-found", func(t *testing.T) {
		sess := connect(t, "ns-other")
		_, err := sess.CallTool(t.Context(), &mcp.CallToolParams{Name: "auth-stream-tool"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "tool not found")
	})
}

// bearerTransport attaches a bearer token to every outbound request.
type bearerTransport struct {
	token string
	next  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// Fission forwards raw tool arguments. A float64 round trip would silently
// change integer identifiers above 2^53 before the function receives them.
func TestToolNumericArguments(t *testing.T) {
	t.Parallel()
	const args = `{"count":3.0,"size":1e2,"id":9007199254740993}`
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var got map[string]json.Number
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		assert.Equal(t, map[string]json.Number{"count": "3.0", "size": "1e2", "id": "9007199254740993"}, got)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(backend.Close)
	reg := NewRegistry()
	e := entry("ns-a", "fn1", "numbers")
	e.InputSchema = []byte(`{"type":"object","additionalProperties":{"type":"integer"}}`)
	reg.Upsert(e)
	s := NewServer(reg, NewProxy(backend.URL, nil, logr.Discard(), 0), NewAuthorizer(nil), logr.Discard())
	s.ApplyToolDelta([]ToolEntry{e}, nil)
	srv := httptest.NewServer(s.HTTPHandler())
	t.Cleanup(srv.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	sess, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })
	res, err := sess.CallTool(t.Context(), &mcp.CallToolParams{Name: e.ToolName, Arguments: json.RawMessage(args)})
	require.NoError(t, err)
	require.NotNil(t, res)
	require.False(t, res.IsError)
}
