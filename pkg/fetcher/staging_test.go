// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package fetcher

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
)

type archiveTransport func(*http.Request) (*http.Response, error)

func (tr archiveTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return tr(r)
}

type readChunk func([]byte) (int, error)

func (r readChunk) Read(p []byte) (int, error) { return r(p) }

func TestFetchOverlappingDownloads(t *testing.T) {
	t.Parallel()
	f := &Fetcher{logger: logr.Discard(), sharedVolumePath: t.TempDir()}
	ctx := t.Context()
	pkg := &fv1.Package{}
	req := FunctionFetchRequest{FetchType: fv1.FETCH_URL, Filename: "out", URL: "https://example.com/first"}
	// Force the retry to finish between two reads of the original response.
	// Both calls have already observed an absent destination.
	called := false
	f.httpClient = &http.Client{Transport: archiveTransport(func(r *http.Request) (*http.Response, error) {
		var body io.Reader = strings.NewReader("winner")
		if r.URL.Path == "/first" {
			body = io.MultiReader(strings.NewReader("part1-"), readChunk(func(p []byte) (int, error) {
				called = true
				retry := req
				retry.URL = "https://example.com/retry"
				code, err := f.Fetch(ctx, pkg, retry)
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, code)
				return copy(p, "part2"), io.EOF
			}))
		}
		return &http.Response{Request: r, StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
	})}
	code, err := f.Fetch(ctx, pkg, req)
	require.True(t, called)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, code)
	data, err := os.ReadFile(filepath.Join(f.sharedVolumePath, req.Filename))
	require.NoError(t, err)
	assert.Equal(t, "winner", string(data))
	entries, err := os.ReadDir(f.sharedVolumePath)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

func TestFetchStagingCleanup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target              string
		badZip, interrupted, keep bool
		want                      int
	}{
		{name: "extract", target: "out", want: 200},
		{name: "keep archive", target: "out", keep: true, want: 200},
		{name: "partial extraction", target: "out", badZip: true, want: 500},
		{name: "rename failure", target: "missing/out", want: 500},
		{name: "interrupted download", target: "out", interrupted: true, want: 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			z := zip.NewWriter(&buf)
			file, err := z.Create("main")
			require.NoError(t, err)
			_, err = io.WriteString(file, "complete")
			require.NoError(t, err)
			if tc.badZip {
				_, err = z.Create("main/child")
				require.NoError(t, err)
			}
			require.NoError(t, z.Close())
			f := &Fetcher{logger: logr.Discard(), sharedVolumePath: t.TempDir()}
			pkg := &fv1.Package{}
			pkg.Spec.Source.Literal = buf.Bytes()
			req := FunctionFetchRequest{FetchType: fv1.FETCH_SOURCE, Filename: tc.target, KeepArchive: tc.keep}
			if tc.interrupted {
				req.FetchType = fv1.FETCH_URL
				req.URL = "https://example.com/source"
				f.httpClient = &http.Client{Transport: archiveTransport(func(r *http.Request) (*http.Response, error) {
					body := readChunk(func(p []byte) (int, error) { return copy(p, "partial"), errors.New("transfer interrupted") })
					return &http.Response{Request: r, StatusCode: 200, Body: io.NopCloser(body)}, nil
				})}
			}
			code, err := f.Fetch(t.Context(), pkg, req)
			if tc.want == 200 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			require.Equal(t, tc.want, code)
			entries, err := os.ReadDir(f.sharedVolumePath)
			require.NoError(t, err)
			if tc.want != 200 {
				assert.Empty(t, entries)
				return
			}
			assert.Len(t, entries, 1)
			target := filepath.Join(f.sharedVolumePath, tc.target)
			want := []byte("complete")
			if tc.keep {
				want = buf.Bytes()
			} else {
				target = filepath.Join(target, "main")
			}
			got, err := os.ReadFile(target)
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestConcurrentFetchPublication(t *testing.T) {
	t.Parallel()
	const count = 8
	f := &Fetcher{logger: logr.Discard(), sharedVolumePath: t.TempDir()}
	dst := filepath.Join(f.sharedVolumePath, "out")
	var writers sync.WaitGroup
	start := make(chan struct{})
	ctx := t.Context()
	for i := range count {
		src := filepath.Join(f.sharedVolumePath, string(rune('a'+i)))
		require.NoError(t, os.WriteFile(src, []byte(src), 0o600))
		writers.Go(func() {
			<-start
			assert.NoError(t, f.publishFetch(ctx, src, dst))
		})
	}
	close(start)
	writers.Wait()

	// The winner moved to dst. Every other source must still be present
	// for its own deferred cleanup.
	entries, err := os.ReadDir(f.sharedVolumePath)
	require.NoError(t, err)
	assert.Len(t, entries, count)
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.NoFileExists(t, string(data))
}

func TestFetchChecksumFailure(t *testing.T) {
	t.Parallel()
	f := &Fetcher{logger: logr.Discard(), sharedVolumePath: t.TempDir()}
	f.httpClient = &http.Client{Transport: archiveTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{Request: r, StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("archive"))}, nil
	})}
	pkg := &fv1.Package{}
	pkg.Spec.Source.URL = "https://example.com/source"
	pkg.Spec.Source.Checksum = fv1.Checksum{Type: fv1.ChecksumTypeSHA256, Sum: strings.Repeat("0", 64)}
	code, err := f.Fetch(t.Context(), pkg, FunctionFetchRequest{FetchType: fv1.FETCH_SOURCE, Filename: "out"})
	require.ErrorContains(t, err, "failed to verify checksum")
	assert.Equal(t, http.StatusBadRequest, code)
	entries, err := os.ReadDir(f.sharedVolumePath)
	require.NoError(t, err)
	assert.Empty(t, entries)
}
