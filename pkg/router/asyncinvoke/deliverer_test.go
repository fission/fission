// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package asyncinvoke

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	hmacauth "github.com/fission/fission/pkg/auth/hmac"
	"github.com/fission/fission/pkg/utils"
)

// Use each server's transport. Closing a parallel httptest server calls
// CloseIdleConnections on the default transport during delivery retries.
func TestHTTPDelivererDelivers(t *testing.T) {
	t.Parallel()
	var (
		gotMethod, gotPath, gotQuery, gotBody string
		gotHeaders                            http.Header
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		gotHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	env := Envelope{
		Namespace: "ns", Function: "fn", Method: http.MethodPut, Query: "a=1",
		Headers: map[string]string{"Content-Type": "application/json", "X-Request-Id": "r1"},
		Body:    []byte("payload"), Depth: 2,
	}
	res := d.Deliver(context.Background(), env, "inv-123", 4)
	require.NoError(t, res.Err)
	assert.Equal(t, http.StatusAccepted, res.StatusCode)

	assert.Equal(t, http.MethodPut, gotMethod)
	assert.Equal(t, "/fission-function/ns/fn", gotPath, "delivers at UrlForFunction target")
	assert.Equal(t, "a=1", gotQuery, "query preserved")
	assert.Equal(t, "payload", gotBody)
	assert.Equal(t, "application/json", gotHeaders.Get("Content-Type"), "envelope headers replayed")
	assert.Equal(t, "r1", gotHeaders.Get("X-Request-Id"))
	assert.Equal(t, "inv-123", gotHeaders.Get(HeaderInvocationID), "invocation id replayed")
	assert.Equal(t, "4", gotHeaders.Get(HeaderInvocationAttempt), "attempt replayed")
	assert.Equal(t, "2", gotHeaders.Get(HeaderInvocationDepth), "depth replayed")
}

func TestHTTPDelivererCapturesAndTruncatesBody(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("a", MaxPayloadBytes+100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, big)
	}))
	defer srv.Close()

	d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	// A destination is declared, so the response body is captured for the result
	// envelope — and flagged truncated when it exceeds the cap.
	env := Envelope{Namespace: "ns", Function: "fn", OnSuccess: &Destination{FunctionName: "next"}}
	res := d.Deliver(context.Background(), env, "id", 1)
	require.NoError(t, res.Err)
	assert.Len(t, res.Body, MaxPayloadBytes, "response body captured and truncated at MaxPayloadBytes")
	assert.True(t, res.BodyTruncated, "over-cap body is flagged truncated")
}

// TestHTTPDelivererSkipsBodyWithoutDestination proves the no-destination fast-path:
// with neither OnSuccess nor OnFailure set the response body is drained, not
// captured, so a destination-less invocation never allocates up to 64KiB.
func TestHTTPDelivererSkipsBodyWithoutDestination(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "response-body")
	}))
	defer srv.Close()

	d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	res := d.Deliver(context.Background(), Envelope{Namespace: "ns", Function: "fn"}, "id", 1)
	require.NoError(t, res.Err)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Nil(t, res.Body, "no destination → body not captured")
	assert.False(t, res.BodyTruncated)
}

// TestHTTPDelivererCapturesOnlyFiringDestinationBody proves the capture is
// status-aware: the body is read only for the destination this outcome fires (2xx
// → OnSuccess, non-2xx → OnFailure), so the non-firing destination's presence does
// not trigger a wasted read.
func TestHTTPDelivererCapturesOnlyFiringDestinationBody(t *testing.T) {
	t.Parallel()
	body := func(status int, env Envelope) []byte {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "resp")
		}))
		defer srv.Close()
		env.Namespace, env.Function = "ns", "fn"
		return NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard()).Deliver(context.Background(), env, "id", 1).Body
	}
	onSuccess := Envelope{OnSuccess: &Destination{FunctionName: "s"}}
	onFailure := Envelope{OnFailure: &Destination{FunctionName: "f"}}

	assert.Equal(t, []byte("resp"), body(http.StatusOK, onSuccess), "2xx + OnSuccess → captured")
	assert.Nil(t, body(http.StatusOK, onFailure), "2xx + only OnFailure → not captured (OnFailure won't fire)")
	assert.Equal(t, []byte("resp"), body(http.StatusForbidden, onFailure), "4xx + OnFailure → captured")
	assert.Nil(t, body(http.StatusForbidden, onSuccess), "4xx + only OnSuccess → not captured (OnSuccess won't fire)")
}

func TestHTTPDelivererDefaultNamespaceFold(t *testing.T) {
	t.Parallel()
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	d.Deliver(context.Background(), Envelope{Namespace: "default", Function: "fn"}, "id", 1)
	assert.Equal(t, "/fission-function/fn", gotPath, "default namespace folds (matches the registered route)")
}

func TestHTTPDelivererMethodDefaultsPost(t *testing.T) {
	t.Parallel()
	var gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	d.Deliver(context.Background(), Envelope{Namespace: "ns", Function: "fn"}, "id", 1) // Method empty
	assert.Equal(t, http.MethodPost, gotMethod)
}

func TestHTTPDelivererTransportError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close() // now unreachable → dial error

	d := NewHTTPDeliverer(url, nil, nil, logr.Discard())
	res := d.Deliver(context.Background(), Envelope{Namespace: "ns", Function: "fn"}, "id", 1)
	assert.Error(t, res.Err, "a transport failure sets Err")
	assert.Zero(t, res.StatusCode)
}

// TestHTTPDelivererHMACAcceptedByVerifier proves the delivery leg's signature is
// byte-compatible with the router's ServiceRouterInternal verifier: a signed
// delivery is accepted and an unsigned one is rejected before the handler.
func TestHTTPDelivererHMACAcceptedByVerifier(t *testing.T) {
	t.Parallel()
	master := []byte("test-master-secret")
	verifier := hmacauth.ServiceVerifier(master, nil, hmacauth.ServiceRouterInternal, hmacauth.VerifierOpts{SkewSec: 60})
	var reached bool
	srv := httptest.NewServer(verifier(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})))
	defer srv.Close()

	env := Envelope{Namespace: "ns", Function: "fn", Body: []byte("x")}

	signed := NewHTTPDeliverer(srv.URL, master, srv.Client().Transport, logr.Discard())
	res := signed.Deliver(context.Background(), env, "id", 1)
	require.NoError(t, res.Err)
	assert.Equal(t, http.StatusOK, res.StatusCode, "signed delivery accepted")
	assert.True(t, reached)

	reached = false
	unsigned := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	res = unsigned.Deliver(context.Background(), env, "id", 1)
	require.NoError(t, res.Err) // a rejection is an HTTP status, not a transport error
	assert.NotEqual(t, http.StatusOK, res.StatusCode, "unsigned delivery rejected")
	assert.False(t, reached, "unsigned delivery blocked before the handler")
}

// TestHTTPDelivererVersionPinned_TargetsVersionedRoute proves a
// FunctionVersion-pinned envelope (RFC-0025 Task 5) is delivered at the
// `:<version>` suffixed internal route, not the bare function route.
func TestHTTPDelivererVersionPinned_TargetsVersionedRoute(t *testing.T) {
	t.Parallel()
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	env := Envelope{Namespace: "ns", Function: "hello", FunctionVersion: "hello-v1"}
	res := d.Deliver(context.Background(), env, "id", 1)
	require.NoError(t, res.Err)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.Equal(t, "/fission-function/ns/hello:hello-v1", gotPath, "delivers at the versioned route")
}

// TestHTTPDelivererVersionPinned_FallsBackOnMarkedNotFound proves the RFC-0025
// Task 5 GC'd-route recovery: a route-miss-MARKED 404 on the versioned route
// (utils.HeaderRouteMiss, stamped only by the router's own internal-listener
// not-found handler) retries immediately against the bare function route,
// within the SAME attempt (the caller sees exactly one DeliveryResult, and it
// reflects the bare route's outcome, not the 404).
func TestHTTPDelivererVersionPinned_FallsBackOnMarkedNotFound(t *testing.T) {
	t.Parallel()
	var gotPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		if strings.Contains(r.URL.Path, ":") {
			// Versioned route GC'd: the router's own not-found handler stamps
			// the route-miss marker on its 404.
			w.Header().Set(utils.HeaderRouteMiss, "1")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK) // bare route still serves
	}))
	defer srv.Close()

	d := NewHTTPDelivererWithVersionCheck(srv.URL, nil, srv.Client().Transport, logr.Discard(), versionDeleted)
	env := Envelope{Namespace: "ns", Function: "hello", FunctionVersion: "hello-vGONE"}
	res := d.Deliver(context.Background(), env, "id", 1)
	require.NoError(t, res.Err)
	assert.Equal(t, http.StatusOK, res.StatusCode, "the fallback attempt's outcome is what the caller sees")
	require.Len(t, gotPaths, 2, "exactly two HTTP attempts: versioned then bare, within one Deliver call")
	assert.Equal(t, "/fission-function/ns/hello:hello-vGONE", gotPaths[0])
	assert.Equal(t, "/fission-function/ns/hello", gotPaths[1])
}

// TestHTTPDelivererVersionPinned_MarkedNotFoundFallsBackExactlyOnce proves the
// fallback cannot cascade: when the BARE route's response is also a marked 404
// (function deleted entirely, both routes gone), the deliverer stops after the
// single fallback — two HTTP attempts total, and the caller sees the 404 to
// settle through the normal matrix (dead-letter), not a retry loop.
func TestHTTPDelivererVersionPinned_MarkedNotFoundFallsBackExactlyOnce(t *testing.T) {
	t.Parallel()
	var attempts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.Header().Set(utils.HeaderRouteMiss, "1")
		w.WriteHeader(http.StatusNotFound) // every route is a route miss
	}))
	defer srv.Close()

	d := NewHTTPDelivererWithVersionCheck(srv.URL, nil, srv.Client().Transport, logr.Discard(), versionDeleted)
	env := Envelope{Namespace: "ns", Function: "hello", FunctionVersion: "hello-vGONE"}
	res := d.Deliver(context.Background(), env, "id", 1)
	require.NoError(t, res.Err)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	assert.Equal(t, 2, attempts, "exactly one fallback: versioned then bare, never a third attempt")
}

// TestHTTPDelivererVersionPinned_NoFallbackOnPlainFunction404 is the C6
// regression guard: a PLAIN 404 — no route-miss marker — is the FUNCTION'S own
// response (the versioned route exists and served the request; the function's
// business logic answered 404), so the deliverer must deliver exactly ONCE and
// relay the 404 into the normal non-2xx settle path (body captured for the
// OnFailure destination, classify → dead-letter), never re-deliver to the
// bare-name route. Pre-fix, this scenario double-invoked the function's
// non-idempotent side effects on every version-pinned async delivery.
func TestHTTPDelivererVersionPinned_NoFallbackOnPlainFunction404(t *testing.T) {
	t.Parallel()
	var attempts int
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNotFound) // the function's own "entity not found"
		_, _ = io.WriteString(w, `{"error":"no such entity"}`)
	}))
	defer srv.Close()

	d := NewHTTPDelivererWithVersionCheck(srv.URL, nil, srv.Client().Transport, logr.Discard(), versionDeleted)
	env := Envelope{
		Namespace: "ns", Function: "lookup", FunctionVersion: "lookup-v3",
		OnFailure: &Destination{FunctionName: "on-fail"},
	}
	res := d.Deliver(context.Background(), env, "id", 1)
	require.NoError(t, res.Err)
	assert.Equal(t, 1, attempts, "a plain function 404 must be delivered exactly once — no bare-route fallback (the pre-fix double invocation)")
	assert.Equal(t, "/fission-function/ns/lookup:lookup-v3", gotPath, "the one delivery went to the versioned route")
	assert.Equal(t, http.StatusNotFound, res.StatusCode, "the function's 404 is relayed as-is into the settle matrix")
	assert.Equal(t, []byte(`{"error":"no such entity"}`), res.Body, "non-2xx body captured for OnFailure, like any other function error status")
	assert.Equal(t, actionKill, classify(res), "settles like any permanent 4xx: dead-letter, not retry/fallback")
}

// TestHTTPDelivererVersionPinned_NoFallbackOnOtherStatus proves the fallback
// is scoped to exactly a route-miss-marked 404 on the versioned route -- any
// OTHER status (this test uses 500) is relayed as-is, with only ONE attempt.
// (The plain-404-vs-marked-404 distinction has its own tests above; this one
// pins the status gate.)
func TestHTTPDelivererVersionPinned_NoFallbackOnOtherStatus(t *testing.T) {
	t.Parallel()
	var attempts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	env := Envelope{Namespace: "ns", Function: "hello", FunctionVersion: "hello-v1"}
	res := d.Deliver(context.Background(), env, "id", 1)
	require.NoError(t, res.Err)
	assert.Equal(t, http.StatusInternalServerError, res.StatusCode)
	assert.Equal(t, 1, attempts, "a non-404 status is relayed without a fallback attempt")
}

// TestHTTPDelivererUnversioned_NoFallbackMachinery proves an unversioned
// envelope (FunctionVersion == "", the pre-Task-5 shape) is unaffected: one
// attempt at the bare route, even on a 404 (nothing to fall back to).
func TestHTTPDelivererUnversioned_NoFallbackMachinery(t *testing.T) {
	t.Parallel()
	var attempts int
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
	res := d.Deliver(context.Background(), Envelope{Namespace: "ns", Function: "hello"}, "id", 1)
	require.NoError(t, res.Err)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	assert.Equal(t, 1, attempts)
	assert.Equal(t, "/fission-function/ns/hello", gotPath)
}

func TestVersionMissRequiresDeletion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		check VersionGoneFunc
	}{
		{"missing check", nil},
		{"route still warming", func(context.Context, string, string) (bool, error) { return false, nil }},
		{"lookup unavailable", func(context.Context, string, string) (bool, error) { return false, context.DeadlineExceeded }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				if len(paths) == 1 {
					w.Header().Set(utils.HeaderRouteMiss, "1")
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srv.Close)
			d := NewHTTPDelivererWithVersionCheck(srv.URL, nil, srv.Client().Transport, logr.Discard(), tc.check)
			env := Envelope{Namespace: "ns", Function: "hello", FunctionVersion: "hello-v1"}
			first := d.Deliver(t.Context(), env, "id", 1)
			require.Equal(t, actionRetry, classify(first))
			require.Len(t, paths, 1)
			second := d.Deliver(t.Context(), env, "id", 2)
			require.Equal(t, actionAck, classify(second))
			assert.Equal(t, []string{"/fission-function/ns/hello:hello-v1", "/fission-function/ns/hello:hello-v1"}, paths)
		})
	}
}

func versionDeleted(context.Context, string, string) (bool, error) { return true, nil }

func TestHTTPDelivererReturnsRedirectToDispatcher(t *testing.T) {
	t.Parallel()
	for _, status := range []int{
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) > 1 {
					w.WriteHeader(http.StatusOK)
					return
				}
				w.Header().Set("Location", "/next")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, "original response")
			}))
			defer srv.Close()
			d := NewHTTPDeliverer(srv.URL, nil, srv.Client().Transport, logr.Discard())
			env := Envelope{
				Namespace: "ns", Function: "fn", FunctionVersion: "fn-v1",
				Body: []byte("event"), OnFailure: &Destination{FunctionName: "failed"},
			}
			res := d.Deliver(t.Context(), env, "id", 1)
			require.NoError(t, res.Err)
			assert.Equal(t, int32(1), requests.Load())
			assert.Equal(t, status, res.StatusCode)
			assert.Equal(t, "original response", string(res.Body))
			assert.Equal(t, actionRetry, classify(res))
		})
	}
}
