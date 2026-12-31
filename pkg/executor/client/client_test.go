// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/utils/correlation"
)

// errorRecordingSink counts Error-level log calls so a test can assert that
// routine churn does NOT escalate to Error.
type errorRecordingSink struct {
	mu        sync.Mutex
	errCalls  int
	lastErrMs string
}

func (s *errorRecordingSink) Init(logr.RuntimeInfo)          {}
func (s *errorRecordingSink) Enabled(int) bool               { return true }
func (s *errorRecordingSink) Info(int, string, ...any)       {}
func (s *errorRecordingSink) WithValues(...any) logr.LogSink { return s }
func (s *errorRecordingSink) WithName(string) logr.LogSink   { return s }
func (s *errorRecordingSink) Error(_ error, msg string, _ ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.errCalls++
	s.lastErrMs = msg
}
func (s *errorRecordingSink) errors() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.errCalls
}

// newTestClient builds a client pointed at url with a plain http.Client (no
// retry transport) so 5xx responses don't add backoff delay to the test.
func newTestClient(sink logr.LogSink, url string) *client {
	return &client{
		logger:      logr.New(sink),
		executorURL: url,
		// Closing a parallel httptest server closes idle connections on
		// http.DefaultTransport. Give each test its own connection pool.
		httpClient: &http.Client{Transport: &http.Transport{}},
	}
}

// TestRequestIDPropagation locks RFC-0015: the executor RPCs carry the
// per-invocation X-Fission-Request-ID from the context so the executor can
// correlate a cold-start with the router request that triggered it.
func TestRequestIDPropagation(t *testing.T) {
	t.Parallel()
	fn := &fv1.Function{Name: "fn", Namespace: "default"}

	tests := []struct {
		name string
		call func(c *client, ctx context.Context) error
	}{
		{
			name: "GetServiceForFunction",
			call: func(c *client, ctx context.Context) error {
				_, err := c.GetServiceForFunction(ctx, fn)
				return err
			},
		},
		{
			name: "EnsureCapacity",
			call: func(c *client, ctx context.Context) error {
				_, err := c.EnsureCapacity(ctx, fn, 0, 0)
				return err
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotID string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotID = r.Header.Get(correlation.HeaderRequestID)
				_, _ = w.Write([]byte("10.0.0.1:8888"))
			}))
			defer srv.Close()

			c := newTestClient(&errorRecordingSink{}, srv.URL)
			ctx := correlation.NewContext(t.Context(), "req-xyz")
			require.NoError(t, tc.call(c, ctx))
			assert.Equal(t, "req-xyz", gotID, "executor RPC must carry the request id")
		})
	}
}

// TestFlushTapsNotFoundDoesNotEscalate locks the fix: a 404 from the executor
// (some tapped addresses expired — routine churn) must reset the failure
// counter and never reach the Error-level "serving pods at risk" escalation,
// even when it happens many times in a row. Only genuine failures escalate.
func TestFlushTapsNotFoundDoesNotEscalate(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Not found", http.StatusNotFound)
	}))
	defer srv.Close()

	sink := &errorRecordingSink{}
	c := newTestClient(sink, srv.URL)
	batch := map[string]TapServiceRequest{"u": {ServiceURL: "http://10.0.0.1:8888"}}

	before := counterValue(t, "fission_router_tap_flush_notfound_total")
	rounds := tapFailureEscalation + 3
	for range rounds {
		c.flushTaps(batch)
	}
	assert.Zero(t, sink.errors(), "routine 404 churn must not escalate to Error")
	assert.Zero(t, c.tapFailures.Load(), "a 404 must reset the failure counter")
	// The 404s stay observable via a distinct counter, so a SUSTAINED rate
	// (an index/registration drift, not churn) is still visible without
	// tripping the failure alarm.
	assert.Equal(t, float64(rounds), counterValue(t, "fission_router_tap_flush_notfound_total")-before,
		"each 404 flush must increment the NotFound counter")
}

// TestFlushTapsGenuineFailureEscalates is the other half: a real failure
// (5xx — executor errored) must escalate to Error once it persists past the
// threshold, so a truly stuck tap path is still surfaced.
func TestFlushTapsGenuineFailureEscalates(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	sink := &errorRecordingSink{}
	c := newTestClient(sink, srv.URL)
	batch := map[string]TapServiceRequest{"u": {ServiceURL: "http://10.0.0.1:8888"}}

	for range tapFailureEscalation {
		c.flushTaps(batch)
	}
	require.Positive(t, sink.errors(), "a persistent genuine failure must escalate to Error")
	assert.Equal(t, "tap flush failing persistently; idle reaper may reap serving pods", sink.lastErrMs)
}

func TestAdmissionRoundTrip(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"getServiceForFunction", "ensureCapacity"} {
		for mode, want := range map[string]string{"legacy": "", "identified": "server-issued"} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v2/unTapService" {
						var body map[string]json.RawMessage
						assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
						if want == "" {
							assert.NotContains(t, body, "AdmissionID")
						} else {
							assert.JSONEq(t, `"`+want+`"`, string(body["AdmissionID"]))
						}
						return
					}
					assert.Equal(t, "/v2/"+path, r.URL.Path)
					assert.Equal(t, "1", r.Header.Get(AdmissionHeader))
					if want != "" {
						w.Header().Set(AdmissionHeader, want)
					}
					_, _ = w.Write([]byte("pod:8888"))
				}))
				t.Cleanup(srv.Close)
				c := newTestClient(&errorRecordingSink{}, srv.URL)
				fn := &fv1.Function{Name: "fn", Namespace: "default"}
				id := "stale"
				ctx := WithAdmission(t.Context(), &id)
				var addr string
				var err error
				if path == "ensureCapacity" {
					addr, err = c.EnsureCapacity(ctx, fn, 1, 1)
				} else {
					addr, err = c.GetServiceForFunction(ctx, fn)
				}
				require.NoError(t, err)
				require.Equal(t, "pod:8888", addr)
				require.Equal(t, want, id)
				require.NoError(t, c.UnTapService(WithAdmission(t.Context(), &id), fn.ObjectMeta, fn.GetExecutorType(), &url.URL{Scheme: "http", Host: addr}))
			})
		}
	}
}

type admissionTransport func(*http.Request) (*http.Response, error)

func (f admissionTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAddressConfirmation(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"getServiceForFunction", "ensureCapacity"} {
		for _, mode := range []string{"success", "lostReply", "expired"} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					c := newTestClient(&errorRecordingSink{}, "http://executor")
					fn := &fv1.Function{Name: "fn", Namespace: "default"}
					fn.UID = "test"
					fn.Generation = 3
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					var calls []string
					c.httpClient.Transport = admissionTransport(func(r *http.Request) (*http.Response, error) {
						defer r.Body.Close()
						calls = append(calls, r.URL.Path)
						resp := &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}
						switch r.URL.Path {
						case "/v2/" + path:
							assert.Equal(t, "1", r.Header.Get(ConfirmAdmissionHeader))
							resp.Body = io.NopCloser(strings.NewReader(`{"Address":"[::1]:8888","ID":"offer"}`))
						case "/v2/confirmAdmission", "/v2/unTapService":
							var req TapServiceRequest
							assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
							assert.Equal(t, "offer", req.AdmissionID)
							assert.Equal(t, "[::1]:8888", req.ServiceURL)
							assert.Equal(t, fn.UID, req.FnMetadata.UID)
							assert.Equal(t, fn.Generation, req.FnMetadata.Generation)
							if r.URL.Path == "/v2/confirmAdmission" {
								switch mode {
								case "lostReply":
									cancel()
									return nil, errors.New("lost response")
								case "expired":
									resp.StatusCode = http.StatusConflict
								}
							} else {
								assert.NoError(t, r.Context().Err())
							}
						}
						return resp, nil
					})
					var addr, id string
					var err error
					ctx = WithAdmission(ctx, &id)
					if path == "ensureCapacity" {
						addr, err = c.EnsureCapacity(ctx, fn, 1, 1)
					} else {
						addr, err = c.GetServiceForFunction(ctx, fn)
					}
					synctest.Wait()
					want := []string{"/v2/" + path, "/v2/confirmAdmission"}
					if mode == "success" {
						require.NoError(t, err)
						assert.Equal(t, "[::1]:8888", addr)
						assert.Equal(t, "offer", id)
					} else {
						require.Error(t, err)
						assert.Empty(t, addr)
						assert.Empty(t, id)
						want = append(want, "/v2/unTapService")
					}
					assert.Equal(t, want, calls)
				})
			})
		}
	}
}

func TestTapBatchDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newTestClient(&errorRecordingSink{}, "http://executor")
		c.httpClient.Transport = admissionTransport(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(time.Minute):
				return nil, errors.New("executor still silent")
			}
		})
		start := time.Now()
		c.flushTaps(map[string]TapServiceRequest{"pod": {ServiceURL: "http://pod:8888"}})
		assert.LessOrEqual(t, time.Since(start), 5*time.Second, "batch was still waiting after the next tick")
		assert.EqualValues(t, 1, c.tapFailures.Load())
	})
}

func TestTapWorkerHandoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newTestClient(&errorRecordingSink{}, "http://executor")
		fn := &fv1.Function{Name: "fn", Namespace: "default"}
		batches := make(chan []TapServiceRequest, 4)
		c.httpClient.Transport = admissionTransport(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			var batch []TapServiceRequest
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&batch))
			batches <- batch
			if len(batch) == 1 && batch[0].ServiceURL == "http://first" {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		tap := func(host string) {
			c.TapService(fn.ObjectMeta, fn.GetExecutorType(), url.URL{Scheme: "http", Host: host})
		}
		tap("first")
		time.Sleep(tapInterval)
		synctest.Wait()
		require.Len(t, batches, 1)
		first := <-batches
		require.Len(t, first, 1)
		assert.Equal(t, "http://first", first[0].ServiceURL)
		for range 200 {
			go tap("next")
		}
		synctest.Wait()
		assert.Empty(t, batches)
		time.Sleep(tapInterval)
		synctest.Wait()
		require.Len(t, batches, 1)
		next := <-batches
		require.Len(t, next, 1)
		assert.Equal(t, "http://next", next[0].ServiceURL)
		assert.Zero(t, c.tapFailures.Load())
		assert.Nil(t, c.tappedByURL)
		tap("restarted")
		time.Sleep(tapInterval)
		synctest.Wait()
		require.Len(t, batches, 1)
		restarted := <-batches
		require.Len(t, restarted, 1)
		assert.Equal(t, "http://restarted", restarted[0].ServiceURL)
		assert.Nil(t, c.tappedByURL)
	})
}
