// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package scenario

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestColdStartProbe(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"truncated", "disconnected", "redirect"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/invoke" {
					t.Error("probe followed redirect")
					return
				}
				if calls.Add(1) == 1 {
					switch failure {
					case "truncated":
						w.Header().Set("Content-Length", "12")
						_, _ = w.Write([]byte("part"))
					case "disconnected":
						panic(http.ErrAbortHandler)
					case "redirect":
						http.Redirect(w, r, "/other", http.StatusFound)
					}
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(srv.Close)
			elapsed, ok := measureFirstSuccess(t.Context(), srv.URL+"/invoke", 5*time.Second)
			require.True(t, ok)
			assert.Equal(t, int32(2), calls.Load())
			assert.GreaterOrEqual(t, elapsed, 200*time.Millisecond)
		})
	}
}
