// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/builder"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBuildRetryPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		first    int
		clean    bool
		attempts int
	}{
		{"command failure", http.StatusInternalServerError, false, 1},
		{"builder unavailable", http.StatusServiceUnavailable, false, 2},
		{"rate limited before build", http.StatusTooManyRequests, false, 2},
		{"cleanup failure", http.StatusInternalServerError, true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				attempts := 0
				c := makeBuilderClient(logr.Discard(), "http://builder", func(http.RoundTripper) http.RoundTripper {
					return transportFunc(func(r *http.Request) (*http.Response, error) {
						attempts++
						if r.Body != nil {
							require.NoError(t, r.Body.Close())
						}
						code := http.StatusOK
						body := "{}"
						if attempts == 1 {
							code = tc.first
							body = `{"artifactFilename":"output","buildLogs":"compiler failed"}`
						}
						return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
					})
				})
				if tc.clean {
					require.NoError(t, c.Clean(t.Context(), "source"))
				} else {
					resp, err := c.Build(t.Context(), &builder.PackageBuildRequest{})
					if tc.attempts == 1 {
						assert.Error(t, err)
						require.NotNil(t, resp)
						assert.Equal(t, "compiler failed", resp.BuildLogs)
					} else {
						require.NoError(t, err)
					}
				}
				assert.Equal(t, tc.attempts, attempts)
			})
		})
	}
}
