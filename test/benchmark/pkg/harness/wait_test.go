// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPollDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		blocked bool
	}{
		{"in flight", true}, {"between attempts", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				calls := 0
				err := Poll(t.Context(), time.Second, time.Minute, func(ctx context.Context) (bool, error) {
					calls++
					if tc.blocked {
						select {
						case <-ctx.Done():
							return false, ctx.Err()
						case <-time.After(time.Minute):
							return true, nil
						}
					}
					return false, nil
				})
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Equal(t, time.Second, time.Since(start))
				assert.Equal(t, 1, calls)
			})
		})
	}
}

func TestPollCancelledBeforeStart(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := Poll(ctx, time.Minute, time.Second, func(context.Context) (bool, error) {
		t.Error("unexpected probe")
		return true, nil
	})
	require.ErrorIs(t, err, context.Canceled)
}

func TestWaitForRoutable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		methods []string
		want    string
	}{
		{"default", nil, http.MethodGet},
		{"post only", []string{http.MethodPost}, http.MethodPost},
		{"primary", []string{http.MethodPost, http.MethodGet}, http.MethodPost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.want, r.Method)
				assert.Equal(t, "/warm", r.URL.Path)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer srv.Close()
			env := Env{routerURL: srv.URL}
			route := RouteOptions{URL: "/warm", Methods: tc.methods}
			require.NoError(t, env.WaitForRoutable(t.Context(), route, 5*time.Second))
		})
	}
}

type probeTransport func(*http.Request) (*http.Response, error)

func (f probeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbeTiming(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		statuses []int
		want     time.Duration
	}{
		{"propagation", []int{404, 404, 204}, time.Second},
		{"provisioning", []int{404, 503, 404, 200}, 5 * time.Second},
		{"disconnect", []int{0, 200}, 32 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				i := 0
				client := &http.Client{Transport: probeTransport(func(*http.Request) (*http.Response, error) {
					status := tc.statuses[i]
					i++
					if status == 0 {
						time.Sleep(30 * time.Second)
						return nil, context.DeadlineExceeded
					}
					time.Sleep(time.Second)
					return &http.Response{StatusCode: status, Body: http.NoBody}, nil
				})}
				got, err := probeRoute(t.Context(), client, http.MethodGet, "http://router", time.Minute, time.Second)
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			})
		})
	}
}
