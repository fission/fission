// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type interruptedStore struct {
	objectStore
	prefix string
}
type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (s interruptedStore) open(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(io.MultiReader(strings.NewReader(s.prefix), brokenReader{})), nil
}

func TestDownloadReadFailure(t *testing.T) {
	t.Parallel()
	for name, prefix := range map[string]string{"before write": "", "after write": strings.Repeat("x", 65536)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ss := &StorageService{logger: logr.Discard(), storageClient: &StorageClient{backend: interruptedStore{prefix: prefix}, logger: logr.Discard()}}
			server := httptest.NewServer(http.HandlerFunc(ss.downloadHandler))
			defer server.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"?id=archive", nil)
			require.NoError(t, err)
			resp, err := server.Client().Do(req)
			if err != nil && prefix != "" {
				return
			}
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if prefix == "" {
				assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
				return
			}
			assert.Error(t, err)
			assert.False(t, strings.Contains(string(body), "Error writing response"))
		})
	}
}
