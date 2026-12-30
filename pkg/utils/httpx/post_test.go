// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package httpx

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPostWithConnRetry_Success(t *testing.T) {
	var gotContentType, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotContentType = r.Header.Get("Content-Type")
		b := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(b)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	attempts := 0
	err := PostWithConnRetry(t.Context(), srv.Client(), srv.URL, "application/json",
		[]byte(`{"k":"v"}`), logr.Discard(), 3, func() { attempts++ })

	require.NoError(t, err)
	assert.Equal(t, 1, attempts, "a 2xx on the first try should not retry")
	assert.Equal(t, "application/json", gotContentType)
	assert.Equal(t, `{"k":"v"}`, gotBody)
}

func TestPostWithConnRetry_HTTPErrorNoRetry(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	err := PostWithConnRetry(t.Context(), srv.Client(), srv.URL, "application/json",
		nil, logr.Discard(), 3, func() { attempts++ })

	require.Error(t, err)
	assert.Equal(t, 1, attempts, "an HTTP 5xx is not a connection error and must not be retried")
}

func TestPostWithConnRetry_ConnRefused(t *testing.T) {
	// Bind then immediately close a listener to obtain a definitely-unused port,
	// so the dial is refused rather than hanging.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	attempts := 0
	err := PostWithConnRetry(t.Context(), http.DefaultClient, url, "application/json",
		nil, logr.Discard(), 1, func() { attempts++ })

	require.Error(t, err)
	assert.Equal(t, 1, attempts)
	assert.Contains(t, err.Error(), "post ")
}

func TestSpecializePostOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  int
		success bool
	}{
		{"lost response", 0, false},
		{"redirect", http.StatusTemporaryRedirect, false},
		{"redirect to get", http.StatusFound, false},
		{"upgrade", http.StatusSwitchingProtocols, false},
		{"node loaded", http.StatusAccepted, true},
		{"complete", http.StatusNoContent, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) > 1 {
					w.WriteHeader(http.StatusOK)
					return
				}
				if tc.status == 0 {
					panic(http.ErrAbortHandler)
				}
				if tc.status == 307 || tc.status == 302 {
					w.Header().Set("Location", "/other")
				}
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(srv.Close)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := PostWithConnRetry(ctx, srv.Client(), srv.URL, "application/json", []byte("{}"), logr.Discard(), 3, nil)
			assert.EqualValues(t, 1, requests.Load())
			if tc.success {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

type loadTransport func(*http.Request) (*http.Response, error)

func (f loadTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLoadDialRetry(t *testing.T) {
	t.Parallel()
	for _, connected := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: loadTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				data, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.NoError(t, r.Body.Close())
				assert.Equal(t, "load", string(data))
				if calls == 1 {
					if connected {
						httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
					}
					return nil, syscall.ECONNREFUSED
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})}
			err := PostWithConnRetry(t.Context(), client, "http://runtime.test/specialize", "text/plain", []byte("load"), logr.Discard(), 2, nil)
			if connected {
				require.ErrorIs(t, err, syscall.ECONNREFUSED)
				assert.Equal(t, 1, calls)
			} else {
				require.NoError(t, err)
				assert.Equal(t, 2, calls)
			}
		})
	}
}
