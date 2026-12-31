// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPeekTopic(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		body     string
		retained bool
		invalid  bool
	}{
		{"empty", `{"head":3,"events":[]}`, false, false},
		{"pending", `{"head":3,"events":[{"seq":3}]}`, true, false},
		{"missing tail", `{"head":3}`, false, true},
		{"missing head", `{"events":[]}`, false, true},
		{"truncated", `{"head":3,"events":[`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/v1/eventing/topic/peek", r.URL.Path)
				assert.Equal(t, "orders", r.URL.Query().Get("topic"))
				assert.Equal(t, "tenant", r.URL.Query().Get("namespace"))
				assert.Equal(t, "1", r.URL.Query().Get("limit"))
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			env := Env{Namespace: "tenant", routerInternalURL: srv.URL}
			head, retained, err := env.PeekTopic(t.Context(), "orders")
			if tc.invalid {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.EqualValues(t, 3, head)
			assert.Equal(t, tc.retained, retained)
		})
	}
}
