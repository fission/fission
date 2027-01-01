// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	fake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

func TestSpecializeRuntimeRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
		version, attempts, status int
		duration                  time.Duration
		cause                     error
	}{
		{"late bind", 2, 11, 200, 875 * time.Millisecond, nil},
		{"refused", 2, 2, 200, 25 * time.Millisecond, nil},
		{"v1", 1, 2, 200, 25 * time.Millisecond, nil},
		{"dial", 2, 2, 200, 25 * time.Millisecond, nil},
		{"connected", 2, 1, 500, 0, syscall.ECONNREFUSED},
		{"reset", 2, 1, 500, 0, syscall.ECONNRESET},
		{"redirect", 2, 1, 307, 0, nil},
		{"runtime error", 2, 1, 503, 0, nil},
		{"dial timeout", 2, 1, 500, envSpecializeWaitBudget, context.DeadlineExceeded},
		{"backoff timeout", 2, 1, 500, envSpecializeWaitBudget, context.DeadlineExceeded},
		{"caller timeout", 2, 1, 500, time.Millisecond, context.DeadlineExceeded},
		{"slow load", 2, 1, 200, envSpecializeWaitBudget + time.Second, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				pkg := &fv1.Package{Name: "source", Namespace: "default"}
				pkg.Spec.Source.Literal = []byte("source")
				f := &Fetcher{logger: logr.Discard(), sharedVolumePath: t.TempDir(), fissionClient: fake.NewClientset(pkg)}
				load := FunctionLoadRequest{EnvVersion: tc.version, FunctionName: "run"}
				want, err := json.Marshal(load)
				require.NoError(t, err)
				attempts := 0
				start := time.Now()
				f.httpClient = &http.Client{Transport: archiveTransport(func(r *http.Request) (*http.Response, error) {
					attempts++
					body, err := io.ReadAll(r.Body)
					require.NoError(t, err)
					require.NoError(t, r.Body.Close())
					assert.Equal(t, http.MethodPost, r.Method)
					if tc.version == 1 {
						assert.Empty(t, body)
						assert.Equal(t, "/specialize", r.URL.Path)
					} else {
						assert.Equal(t, string(want), string(body))
						assert.Equal(t, "/v2/specialize", r.URL.Path)
					}
					if tc.name == "late bind" && time.Since(start) < 800*time.Millisecond {
						return nil, syscall.ECONNREFUSED
					}
					if attempts == 1 {
						switch tc.name {
						case "connected", "slow load":
							if trace := httptrace.ContextClientTrace(r.Context()); trace != nil && trace.GotConn != nil {
								trace.GotConn(httptrace.GotConnInfo{})
							}
							if tc.name == "connected" {
								return nil, syscall.ECONNREFUSED
							}
							select {
							case <-time.After(tc.duration):
							case <-r.Context().Done():
								return nil, r.Context().Err()
							}
						case "refused", "v1", "caller timeout":
							return nil, syscall.ECONNREFUSED
						case "dial":
							return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ENETUNREACH}
						case "reset":
							return nil, syscall.ECONNRESET
						case "redirect":
							return &http.Response{StatusCode: 307, Header: http.Header{"Location": []string{"/other"}}, Body: http.NoBody}, nil
						case "runtime error":
							return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
						case "dial timeout":
							select {
							case <-time.After(envSpecializeWaitBudget + time.Second):
								return nil, syscall.ECONNREFUSED
							case <-r.Context().Done():
								return nil, r.Context().Err()
							}
						case "backoff timeout":
							<-time.After(envSpecializeWaitBudget - time.Millisecond)
							return nil, syscall.ECONNREFUSED
						}
					}
					return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
				})}
				ctx := t.Context()
				if tc.name == "caller timeout" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, time.Millisecond)
					defer cancel()
				}
				code, err := f.SpecializePod(ctx, FunctionFetchRequest{Package: pkg.ObjectMeta, Filename: "out", FetchType: fv1.FETCH_SOURCE}, load)
				assert.Equal(t, tc.attempts, attempts)
				assert.Equal(t, tc.duration, time.Since(start))
				assert.Equal(t, tc.status, code)
				if tc.cause != nil {
					require.ErrorIs(t, err, tc.cause)
				} else if tc.status != 200 {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
			})
		})
	}
}

// NewSpecializationTestFetcher wires the runtime transport for the external
// HTTP protocol test without binding the fixed production runtime port.
func NewSpecializationTestFetcher(t *testing.T, fc *fake.Clientset, rt http.RoundTripper) *Fetcher {
	t.Helper()
	return &Fetcher{logger: logr.Discard(), sharedVolumePath: t.TempDir(), fissionClient: fc, httpClient: &http.Client{Transport: rt}}
}
