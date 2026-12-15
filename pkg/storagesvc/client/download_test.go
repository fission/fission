// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArchiveURLRoundTrip(t *testing.T) {
	t.Parallel()
	c := MakeClient("http://storage.test", nil)
	for _, id := range []string{"team+prod/pkg", "root/a&b/pkg", "a#b?c/100% + &"} {
		u, err := url.Parse(c.GetUrl(id))
		require.NoError(t, err)
		assert.Equal(t, url.Values{"id": {id}}, u.Query())
	}
}

func TestDownloadPublication(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"truncated", "concurrent writer", "success", "existing", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			dst := filepath.Join(dir, "archive")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if scenario == "existing" || scenario == "cancelled" {
					t.Error("unexpected request")
					return
				}
				assert.NoFileExists(t, dst)
				if scenario == "concurrent writer" {
					assert.NoError(t, os.WriteFile(dst, []byte("other"), 0600))
				}
				w.Header().Set("Content-Length", "7")
				fmt.Fprint(w, "abc")
				if scenario != "truncated" {
					fmt.Fprint(w, "defg")
				}
			}))
			defer server.Close()
			if scenario == "existing" {
				require.NoError(t, os.WriteFile(dst, []byte("other"), 0600))
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "cancelled" {
				cancel()
			}
			err := MakeClient(server.URL, nil).Download(ctx, "id", dst)
			if scenario == "success" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			entries, readErr := os.ReadDir(dir)
			require.NoError(t, readErr)
			if scenario == "truncated" || scenario == "cancelled" {
				assert.Empty(t, entries)
				return
			}
			require.Len(t, entries, 1)
			body, readErr := os.ReadFile(dst)
			require.NoError(t, readErr)
			if scenario == "success" {
				assert.Equal(t, "abcdefg", string(body))
			} else {
				assert.Equal(t, "other", string(body))
			}
		})
	}
}

func TestCancelledUploadReader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := strings.NewReader("payload")
	_, err := MakeClient("http://storage.test", nil).UploadReader(ctx, "file", r, 7, nil)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 7, r.Len())
}

func TestS3ArchiveURL(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"dir/file", "a ?#%+/file", "/absolute/file", "unicode/र"} {
		raw := S3ArchiveURL("archives", key)
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.Equal(t, "archives.s3.amazonaws.com", u.Host)
		assert.Equal(t, "/"+key, u.Path)
		assert.Empty(t, u.RawQuery)
		assert.Empty(t, u.Fragment)
		assert.NotContains(t, raw, "+")
	}
}
