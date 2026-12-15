// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/fission/fission/pkg/utils"
)

func TestKeepArchiveRetry(t *testing.T) {
	t.Parallel()
	f := newOCITestFetcher(t)
	src := filepath.Join(f.sharedVolumePath, "artifact")
	require.NoError(t, os.WriteFile(src, []byte("original"), 0600))
	require.NoError(t, os.WriteFile(src+".zip", []byte("sibling"), 0600))
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, _, err := r.FormFile("uploadfile")
		if !assert.NoError(t, err) {
			w.WriteHeader(400)
			return
		}
		defer file.Close()
		body, err := io.ReadAll(file)
		assert.NoError(t, err)
		assert.Equal(t, "original", string(body))
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"id":"saved"}`)
	}))
	defer server.Close()
	req := &ArchiveUploadRequest{Filename: "artifact", StorageSvcUrl: server.URL}
	first := uploadViaHandler(t, f, req)
	require.Equal(t, http.StatusInternalServerError, first.Code)
	assert.FileExists(t, src)
	second := uploadViaHandler(t, f, req)
	assert.Equal(t, http.StatusOK, second.Code, second.Body.String())
	assert.EqualValues(t, 2, calls.Load())
	sibling, err := os.ReadFile(src + ".zip")
	require.NoError(t, err)
	assert.Equal(t, "sibling", string(sibling))
}

func TestUploadDigestMatchesTransfer(t *testing.T) {
	t.Parallel()
	f := newOCITestFetcher(t)
	src := filepath.Join(f.sharedVolumePath, "artifact")
	require.NoError(t, os.WriteFile(src, []byte("original"), 0600))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := io.Copy(io.Discard, r.Body)
		assert.NoError(t, err)
		for _, path := range []string{src, src + ".zip"} {
			if _, err := os.Stat(path); err == nil {
				assert.NoError(t, os.WriteFile(path, []byte("modified"), 0600))
			}
		}
		fmt.Fprint(w, `{"id":"saved"}`)
	}))
	defer server.Close()
	rr := uploadViaHandler(t, f, &ArchiveUploadRequest{Filename: "artifact", StorageSvcUrl: server.URL})
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	var resp ArchiveUploadResponse
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &resp))
	want, err := utils.GetChecksum(strings.NewReader("original"))
	require.NoError(t, err)
	assert.Equal(t, *want, resp.Checksum)
}

func TestUploadZipIsolation(t *testing.T) {
	t.Parallel()
	f := newOCITestFetcher(t)
	writeArtifactDir(t, f, "artifact")
	sibling := filepath.Join(f.sharedVolumePath, "artifact.zip")
	require.NoError(t, os.WriteFile(sibling, []byte("other"), 0600))
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(w, "{}")
			return
		}
		fmt.Fprint(w, `{"id":"saved"}`)
	}))
	defer server.Close()
	req := &ArchiveUploadRequest{Filename: "artifact", StorageSvcUrl: server.URL, ArchivePackage: true}
	for _, code := range []int{http.StatusInternalServerError, http.StatusOK} {
		rr := uploadViaHandler(t, f, req)
		require.Equal(t, code, rr.Code, rr.Body.String())
		body, err := os.ReadFile(sibling)
		require.NoError(t, err)
		assert.Equal(t, "other", string(body))
		entries, err := os.ReadDir(f.sharedVolumePath)
		require.NoError(t, err)
		assert.Len(t, entries, 2)
	}
}

func TestRemoveUploadedArtifact(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"unchanged", "replaced", "modified"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			base := t.TempDir()
			src := filepath.Join(base, "artifact")
			require.NoError(t, os.WriteFile(src, []byte("old"), 0600))
			info, err := os.Stat(src)
			require.NoError(t, err)
			switch scenario {
			case "replaced":
				require.NoError(t, os.Rename(src, src+".old"))
				require.NoError(t, os.WriteFile(src, []byte("new"), 0600))
			case "modified":
				require.NoError(t, os.WriteFile(src, []byte("modified"), 0600))
			}
			err = removeUploadedArtifact(base, src, info)
			if scenario == "unchanged" {
				require.NoError(t, err)
				assert.NoFileExists(t, src)
			} else {
				require.Error(t, err)
				assert.FileExists(t, src)
			}
		})
	}
}
