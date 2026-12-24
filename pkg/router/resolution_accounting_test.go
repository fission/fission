// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/generated/clientset/versioned/scheme"
	"github.com/fission/fission/pkg/router/endpointcache"
)

type slotReturn struct {
	fn   *fv1.Function
	host string
}

type slotTapper struct {
	nopTapper
	returned chan slotReturn
}

func (s *slotTapper) UnTap(_ context.Context, fn *fv1.Function, u *url.URL) error {
	s.returned <- slotReturn{fn, u.Host}
	return nil
}

type slotDial func(*http.Request) (*http.Response, error)

func (d slotDial) RoundTrip(req *http.Request) (*http.Response, error) { return d(req) }

func TestResolutionAccounting(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"cold", "capacity"} {
		for mode, stream := range map[string]bool{"classic": false, "stream": true} {
			t.Run(path+"/"+mode, func(t *testing.T) {
				t.Parallel()
				stale := poolFn("fn")
				stale.Generation = 1
				fresh := stale.DeepCopy()
				fresh.Generation = 2
				fresh.UID = "replacement"
				index := endpointcache.NewIndex()
				exec := &stubExecutor{addr: "first:8888"}
				capacity := &stubCapacity{addr: "first:8888"}
				f := newFallbackForTest(t, index, exec, capacity)
				f.executor.reader = fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(fresh).Build()
				if path == "capacity" {
					index.ApplySlice(fnSlice("s1", "fn", "default", "10.0.0.1"))
					slot, err := f.Resolve(t.Context(), stale, "")
					require.NoError(t, err)
					require.NotNil(t, slot.Release)
					defer slot.Release()
				}
				synctest.Test(t, func(t *testing.T) {
					tapper := &slotTapper{returned: make(chan slotReturn, 4)}
					rrt := newTestRRT(f, tapper, 2, 1)
					rrt.fn = stale
					rrt.policy.streaming = stream
					rrt.handlerSettles = true
					rrt.params.transportOnce.Do(func() {
						rrt.params.otelTransport = slotDial(func(req *http.Request) (*http.Response, error) {
							if req.URL.Host == "first:8888" {
								exec.addr, capacity.addr = "second:8888", "second:8888"
								// A second update lands between the two executor admissions.
								next := fresh.DeepCopy()
								next.Generation++
								f.executor.reader = fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(next).Build()
								return nil, &net.OpError{Op: "dial", Err: errors.New("refused")}
							}
							require.Equal(t, "second:8888", req.URL.Host)
							return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
						})
					})
					req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://router/fission-function/fn", nil)
					resp, err := rrt.RoundTrip(req)
					require.NoError(t, err)
					defer resp.Body.Close()
					defer rrt.closeContext()
					synctest.Wait()
					assert.Len(t, tapper.returned, 1, "release only the abandoned slot before drain")
					rrt.settle()
					synctest.Wait()
					assert.Len(t, tapper.returned, 2, "one UnTap for each executor admission")
					close(tapper.returned)
					want := map[string]int64{"first:8888": 2, "second:8888": 3}
					for got := range tapper.returned {
						assert.Equal(t, fresh.UID, got.fn.UID)
						assert.Equal(t, want[got.host], got.fn.Generation)
						delete(want, got.host)
					}
					assert.Empty(t, want)
				})
			})
		}
	}
}

func TestCanceledResolutionBackoff(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"dial", "empty", "redial"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var addr *url.URL
				if path != "empty" {
					addr = mustParseURL(t, "http://first:8888")
				}
				resolver := &scriptedResolver{answers: []*url.URL{addr}}
				tapper := &nopTapper{}
				rrt := newTestRRT(resolver, tapper, 3, 2)
				rrt.params.timeout = time.Minute
				rrt.params.transportOnce.Do(func() {
					rrt.params.otelTransport = slotDial(func(*http.Request) (*http.Response, error) {
						if path == "redial" {
							return nil, &net.OpError{Op: "dial", Err: context.DeadlineExceeded}
						}
						return nil, &net.OpError{Op: "dial", Err: errors.New("refused")}
					})
				})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://router/fission-function/fn", nil)
				done := make(chan error, 1)
				go func() {
					defer rrt.closeContext()
					resp, err := rrt.RoundTrip(req)
					if resp != nil {
						resp.Body.Close()
					}
					done <- err
				}()
				synctest.Wait()
				if path == "redial" {
					assert.Zero(t, tapper.untaps.Load(), "keep ownership while retrying the same address")
				} else if addr != nil {
					assert.EqualValues(t, 1, tapper.untaps.Load(), "abandon the failed dial before the backoff")
				}
				start := time.Now()
				cancel()
				assert.ErrorIs(t, <-done, context.Canceled)
				synctest.Wait()
				assert.Zero(t, time.Since(start))
				assert.EqualValues(t, 1, resolver.calls.Load())
				if addr == nil {
					assert.Zero(t, tapper.untaps.Load())
				} else {
					assert.EqualValues(t, 1, tapper.untaps.Load())
				}
			})
		})
	}
}

func TestRetryPreservesFunctionPath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, prefix, want string
	}{
		{"internal", "/fission-function/fn/orders/42", "", "/orders/42"},
		{"alias", "/fission-function/default/fn:prod/orders/42", "", "/orders/42"},
		{"encoded suffix", "/api/order%2F42", "/api", "/order%2F42"},
		{"repeated prefix", "/api/api/orders", "/api", "/api/orders"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				first := mustParseURL(t, "http://first:8888")
				second := mustParseURL(t, "http://second:8888")
				resolver := &releaseTrackingResolver{answers: []*url.URL{first, second}}
				rrt := newTestRRT(resolver, &nopTapper{}, 2, 1)
				if tc.prefix != "" {
					rrt.trigger = &fv1.HTTPTrigger{}
					rrt.trigger.Spec.Prefix = &tc.prefix
				}
				const query = "?item=a%2Fb&item=b"
				var attempts []string
				rrt.params.transportOnce.Do(func() {
					rrt.params.otelTransport = slotDial(func(req *http.Request) (*http.Response, error) {
						attempts = append(attempts, req.URL.String())
						assert.Equal(t, req.URL.Host, req.Host)
						if len(attempts) == 1 {
							return nil, &net.OpError{Op: "dial", Err: errors.New("refused")}
						}
						return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
					})
				})
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://router"+tc.path+query, nil)
				resp, err := rrt.RoundTrip(req)
				require.NoError(t, err)
				defer rrt.closeContext()
				defer resp.Body.Close()
				assert.Equal(t, []string{first.String() + tc.want + query, second.String() + tc.want + query}, attempts)
			})
		})
	}
}
