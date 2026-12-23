// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils/httpmux"
)

// triggerWithPrefix builds an HTTPTrigger with the given prefix/keepPrefix,
// matching the fields rewriteFunctionURL consults.
func triggerWithPrefix(prefix string, keepPrefix bool) *fv1.HTTPTrigger {
	return &fv1.HTTPTrigger{
		Spec: fv1.HTTPTriggerSpec{
			Prefix:     &prefix,
			KeepPrefix: keepPrefix,
		},
	}
}

// TestRewriteFunctionURL locks the URL-rewrite semantics of the proxy path:
// prefix trimming (HTTPTrigger.Spec.Prefix with/without KeepPrefix), the
// default /fission-function/<ns>/<name> stripping with default-namespace
// folding, leading-slash normalization, and scheme/host rewriting to the
// resolved service URL. These are golden tests written before the logic was
// extracted out of RetryingRoundTripper.RoundTrip — do not change expectations
// without an explicit behavior-change decision.
func TestRewriteFunctionURL(t *testing.T) {
	t.Parallel()
	svcURL, err := url.Parse("http://10.1.2.3:8888")
	require.NoError(t, err)

	tests := []struct {
		name     string
		trigger  *fv1.HTTPTrigger
		fnMeta   metav1.ObjectMeta
		reqURL   string
		wantPath string
	}{
		{
			name:     "trigger prefix trimmed",
			trigger:  triggerWithPrefix("/api", false),
			fnMeta:   metav1.ObjectMeta{Name: "foo", Namespace: "default"},
			reqURL:   "http://router.example/api/users?x=1",
			wantPath: "/users",
		},
		{
			name:     "trigger prefix kept",
			trigger:  triggerWithPrefix("/api", true),
			fnMeta:   metav1.ObjectMeta{Name: "foo", Namespace: "default"},
			reqURL:   "http://router.example/api/users",
			wantPath: "/api/users",
		},
		{
			name:     "trigger prefix equals full path normalizes to root",
			trigger:  triggerWithPrefix("/api", false),
			fnMeta:   metav1.ObjectMeta{Name: "foo", Namespace: "default"},
			reqURL:   "http://router.example/api",
			wantPath: "/",
		},
		{
			name:     "default namespace function url subpath",
			trigger:  nil,
			fnMeta:   metav1.ObjectMeta{Name: "foo", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/foo/sub",
			wantPath: "/sub",
		},
		{
			name:     "default namespace function url exact",
			trigger:  nil,
			fnMeta:   metav1.ObjectMeta{Name: "foo", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/foo",
			wantPath: "/",
		},
		{
			name:     "non-default namespace function url",
			trigger:  nil,
			fnMeta:   metav1.ObjectMeta{Name: "foo", Namespace: "ns1"},
			reqURL:   "http://router.example/fission-function/ns1/foo/x",
			wantPath: "/x",
		},
		{
			name:     "relative url without prefix rewrites to root",
			trigger:  nil,
			fnMeta:   metav1.ObjectMeta{Name: "foo", Namespace: "default"},
			reqURL:   "http://router.example/myroute",
			wantPath: "/",
		},
		{
			name:     "empty trigger prefix falls back to function url",
			trigger:  triggerWithPrefix("", false),
			fnMeta:   metav1.ObjectMeta{Name: "foo", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/foo/sub",
			wantPath: "/sub",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("GET", tt.reqURL, nil)
			wantQuery := req.URL.RawQuery

			rewriteFunctionURL(logr.Discard(), req, tt.trigger, functionURLBases(&tt.fnMeta), svcURL)

			assert.Equal(t, tt.wantPath, req.URL.Path)
			assert.Equal(t, "http", req.URL.Scheme)
			assert.Equal(t, "10.1.2.3:8888", req.URL.Host)
			assert.Equal(t, "10.1.2.3:8888", req.Host)
			assert.Equal(t, wantQuery, req.URL.RawQuery, "query string must be left intact")
		})
	}
}

// TestRewriteFunctionURLSuffixAware pins the RFC-0025 fix: a direct internal
// invocation through a materialized `:<alias>`/`:<version>` route must strip
// the WHOLE "/fission-function/[<ns>/]<name>:<suffix>" prefix, leaving the
// exact same pod-visible path a plain (unsuffixed) invocation would get —
// across every grammar form internalRouteExactURLs registers (folded/
// qualified × default/non-default namespace) and with/without a subpath.
// Before the fix: the folded and non-default-qualified forms left a garbage
// "/:<suffix>" leading segment, and the qualified-default form dropped the
// path (and subpath) entirely.
func TestRewriteFunctionURLSuffixAware(t *testing.T) {
	t.Parallel()
	svcURL, err := url.Parse("http://10.1.2.3:8888")
	require.NoError(t, err)

	tests := []struct {
		name     string
		fnMeta   metav1.ObjectMeta
		reqURL   string
		wantPath string
	}{
		{
			name:     "folded default ns, alias suffix, no subpath",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/hello:prod",
			wantPath: "/",
		},
		{
			name:     "folded default ns, alias suffix, with subpath",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/hello:prod/orders/5",
			wantPath: "/orders/5",
		},
		{
			name:     "qualified default ns, alias suffix, no subpath",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/default/hello:prod",
			wantPath: "/",
		},
		{
			name:     "qualified default ns, alias suffix, with subpath",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/default/hello:prod/orders/5",
			wantPath: "/orders/5",
		},
		{
			name:     "non-default ns, alias suffix, no subpath",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "myns"},
			reqURL:   "http://router.example/fission-function/myns/hello:prod",
			wantPath: "/",
		},
		{
			name:     "non-default ns, alias suffix, with subpath",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "myns"},
			reqURL:   "http://router.example/fission-function/myns/hello:prod/orders/5",
			wantPath: "/orders/5",
		},
		{
			name:     "folded default ns, version suffix, with subpath",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/hello:hello-v1/orders/5",
			wantPath: "/orders/5",
		},
		{
			name:     "no suffix still works (regression guard)",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/hello/orders/5",
			wantPath: "/orders/5",
		},
		{
			name:     "different function's name is not a false-positive substring match",
			fnMeta:   metav1.ObjectMeta{Name: "hello", Namespace: "default"},
			reqURL:   "http://router.example/fission-function/helloworld",
			wantPath: "/",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("GET", tt.reqURL, nil)
			rewriteFunctionURL(logr.Discard(), req, nil, functionURLBases(&tt.fnMeta), svcURL)
			assert.Equal(t, tt.wantPath, req.URL.Path)
		})
	}
}

// TestAddForwardedHostHeader locks the Forwarded / X-Forwarded-Host semantics:
// pre-set headers from an external proxy are left intact; otherwise both
// headers are derived from the request host.
func TestAddForwardedHostHeader(t *testing.T) {
	t.Parallel()

	t.Run("existing Forwarded header left intact", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest("GET", "http://router.example/x", nil)
		req.Header.Set(FORWARDED, "host=upstream.example;")
		addForwardedHostHeader(req)
		assert.Equal(t, "host=upstream.example;", req.Header.Get(FORWARDED))
		assert.Empty(t, req.Header.Get(X_FORWARDED_HOST))
	})

	t.Run("existing X-Forwarded-Host header left intact", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest("GET", "http://router.example/x", nil)
		req.Header.Set(X_FORWARDED_HOST, "upstream.example")
		addForwardedHostHeader(req)
		assert.Empty(t, req.Header.Get(FORWARDED))
		assert.Equal(t, "upstream.example", req.Header.Get(X_FORWARDED_HOST))
	})

	// Host-form cases: same body, varying host and expected quoting.
	cases := []struct {
		name, host, wantForwarded string
	}{
		{"fqdn host", "example.com:8888", "host=example.com:8888;"},
		{"ipv4 host", "10.0.0.1:8888", "host=10.0.0.1:8888;"},
		{"fqdn host without port", "example.com", "host=example.com;"},
		// RFC 7239: an IPv6 node identifier contains colons and must be quoted.
		{"ipv6 host with port is quoted", "[2001:db8::1]:8888", `host="[2001:db8::1]:8888";`},
		{"bare ipv6 host is quoted", "2001:db8::1", `host="2001:db8::1";`},
		{"bracketed port-less ipv6 host is quoted", "[2001:db8::1]", `host="[2001:db8::1]";`},
		{"ipv4-mapped ipv6 host is quoted", "[::ffff:10.0.0.1]:8888", `host="[::ffff:10.0.0.1]:8888";`},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest("GET", "http://router.example/x", nil)
			req.Host = tt.host
			addForwardedHostHeader(req)
			assert.Equal(t, tt.wantForwarded, req.Header.Get(FORWARDED))
			assert.Equal(t, tt.host, req.Header.Get(X_FORWARDED_HOST))
		})
	}
}

func TestRewriteEscapedSuffix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, want string
		trigger          *fv1.HTTPTrigger
	}{
		{"prefix", "/api/a%2Fb", "/a%2Fb", triggerWithPrefix("/api", false)},
		{"escaped prefix", "/%61pi/a%2fb", "/a%2fb", triggerWithPrefix("/api", false)},
		{"unicode prefix", "/caf%C3%A9/a%2Fb", "/a%2Fb", triggerWithPrefix("/café", false)},
		{"trailing slash", "/api/a%2Fb", "/a%2Fb", triggerWithPrefix("/api/", false)},
		{"escaped separator", "/api%2Fa%2Fb", "/a%2Fb", triggerWithPrefix("/api", false)},
		{"keep", "/api/a%2Fb", "/api/a%2Fb", triggerWithPrefix("/api", true)},
		{"internal", "/fission-function/fn:prod/a%2Fb", "/a%2Fb", nil},
		{"root", "/other/a%2Fb", "/", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const query = "?q=a%2Fb"
			req := httptest.NewRequestWithContext(t.Context(), "GET", "http://router"+tc.path+query, nil)
			svc := mustParseURL(t, "http://pod:8888")
			rewriteFunctionURL(logr.Discard(), req, tc.trigger, []string{"/fission-function/fn"}, svc)
			decoded, err := url.PathUnescape(tc.want)
			require.NoError(t, err)
			assert.Equal(t, decoded, req.URL.Path)
			assert.Equal(t, tc.want+query, req.URL.RequestURI())
		})
	}
}

// FuzzBackendSuffix splits at a known segment boundary. Escapes in the
// removed prefix must not shift or change the remaining segment.
func FuzzBackendSuffix(f *testing.F) {
	f.Add("café", "order/42")
	f.Add("a/b", "%2F")
	f.Add("", "")
	f.Fuzz(func(t *testing.T, prefix, segment string) {
		rawPrefix := "/" + url.PathEscape(prefix)
		rawSuffix := "/" + url.PathEscape(segment)
		u := &url.URL{Path: "/" + prefix + "/" + segment, RawPath: rawPrefix + rawSuffix}
		setBackendSuffix(u, "/"+segment)
		assert.Equal(t, "/"+segment, u.Path)
		assert.Equal(t, rawSuffix, u.EscapedPath())
	})
}

func TestMatchedTriggerPrefix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, prefix, path, want, param string
		encoded, keep                   bool
	}{
		{"variable", "/team/{id}", "/team/red/items", "/items", "red", false, false},
		{"exact", "/team/{id}", "/team/red", "/", "red", false, false},
		{"regexp", "/team/{id:[0-9]{2}}/", "/team/42/items", "/items", "42", false, false},
		{"multi-segment", "/team/{id:.+}/view", "/team/a/b/view/items", "/items", "a/b", false, false},
		{"encoded variable", "/team/{id}", "/team/a%2Fb/order%2F1", "/order%2F1", "a%2Fb", true, false},
		{"encoded literal", "/team%2Fred", "/team%2Fred/items", "/items", "", true, false},
		{"encoded exact", "/team%2Fred", "/team%2Fred", "/", "", true, false},
		{"keep", "/team/{id}", "/team/red/items", "/team/red/items", "red", false, true},
		{"double slash", "/team/{id}", "/team/red//items", "//items", "red", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const query = "?key=a%2Fb"
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Seen-Path", r.RequestURI)
				w.Header().Set("Seen-Param", r.Header.Get("X-Fission-Params-id"))
			}))
			defer upstream.Close()
			fh := newHandlerForUpstream(t, streamingFn("prefix", nil), upstream, 5)
			trigger := triggerWithPrefix(tc.prefix, tc.keep)
			trigger.Spec.Methods = []string{http.MethodGet}
			fh.httpTrigger = trigger
			m := httpmux.New()
			if tc.encoded {
				m = httpmux.New(httpmux.WithEncodedPath())
			}
			registerRouteShape(m, deriveRouteShape(trigger), http.HandlerFunc(fh.handler))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://router"+tc.path+query, nil)
			rec := httptest.NewRecorder()
			m.Handler().ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, tc.want+query, rec.Header().Get("Seen-Path"))
			assert.Equal(t, tc.param, rec.Header().Get("Seen-Param"))
		})
	}
}
