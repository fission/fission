// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/utils"
)

func TestPackageDownloadFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		existing, interrupted bool
	}{
		{"failed replace", true, true}, {"failed create", false, true}, {"replace", true, false}, {"create", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			dst := filepath.Join(dir, "package")
			if tc.existing {
				require.NoError(t, os.WriteFile(dst, []byte("original"), 0600))
			}
			var src io.Reader = strings.NewReader("archive")
			if tc.interrupted {
				src = io.MultiReader(src, iotest.ErrReader(io.ErrUnexpectedEOF))
			}
			err := WriteArchiveToFile(dst, src)
			if tc.interrupted {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			} else {
				require.NoError(t, err)
			}
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			if tc.interrupted && !tc.existing {
				assert.Empty(t, entries)
				return
			}
			require.Len(t, entries, 1)
			info, err := os.Stat(dst)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0600), info.Mode().Perm())
			raw, err := os.ReadFile(dst)
			require.NoError(t, err)
			if tc.interrupted {
				assert.Equal(t, "original", string(raw))
			} else {
				assert.Equal(t, "archive", string(raw))
			}
		})
	}
}

func TestPackageDownloadCancelled(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("cancelled request reached server") }))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	body, err := DownloadStrorageURL(ctx, cmd.Client{}, server.URL+"/download")
	if body != nil {
		body.Close()
	}
	assert.ErrorIs(t, err, context.Canceled)
}

func TestPackageDownloadChecksum(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dst := filepath.Join(dir, "archive")
	require.NoError(t, os.WriteFile(dst, []byte("original"), 0600))
	sum, err := utils.GetChecksum(strings.NewReader("verified"))
	require.NoError(t, err)
	err = WritePackageArchive(t.Context(), dst, strings.NewReader("different"), *sum)
	require.ErrorContains(t, err, "checksum mismatch")
	body, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "original", string(body))
	require.NoError(t, WritePackageArchive(t.Context(), dst, strings.NewReader("verified"), *sum))
	body, err = os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "verified", string(body))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestPackageDownloadPreservesSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dst := filepath.Join(dir, "output")
	target := filepath.Join(dir, "target")
	require.NoError(t, os.WriteFile(target, []byte("other"), 0600))
	require.NoError(t, os.Symlink(target, dst))
	require.Error(t, WritePackageArchive(t.Context(), dst, strings.NewReader("new"), fv1.Checksum{}))
	body, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "other", string(body))
}

type trackedBody struct {
	io.Reader
	closed bool
}

func (b *trackedBody) Close() error { b.closed = true; return nil }

func TestPackageDownloadResponse(t *testing.T) {
	t.Parallel()
	body := &trackedBody{Reader: strings.NewReader("failure")}
	_, err := archiveResponse(&http.Response{StatusCode: http.StatusBadGateway, Body: body}, nil)
	require.Error(t, err)
	assert.True(t, body.closed)
	valid, err := validArchiveURL("https://example.org/v1/archive.zip?id=external")
	require.NoError(t, err)
	assert.False(t, valid)
}
